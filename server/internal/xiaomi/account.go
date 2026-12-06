// Package xiaomi connects a member's OH2P speakers to native Multica Chat.
package xiaomi

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"
)

const accountOrigin = "https://account.xiaomi.com"
const minaOrigin = "https://api2.mina.mi.com"
const trainingOrigin = "https://i.ai.mi.com"
const conversationOrigin = "https://userprofile.mina.mi.com"
const responseLimit = 4 << 20

var errProtocol = errors.New("unexpected Xiaomi response")
var errLogin = errors.New("Xiaomi authorization expired or unavailable; run multica xiaomi login")
var errConnection = errors.New("Xiaomi connection failed")

type session struct {
	Device string      `json:"deviceId"`
	User   json.Number `json:"userId"`
	Pass   string      `json:"passToken"`
	Mico   []string    `json:"micoapi"`
}

type Cloud struct {
	http *http.Client
	auth session
	mu   sync.Mutex
}

func newHTTP() *http.Client {
	return &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func Open(path string) (*Cloud, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("read Xiaomi session; run multica xiaomi login or specify --mi-token")
	}
	var s session
	if json.Unmarshal(b, &s) != nil || s.User == "" || len(s.Mico) != 2 || s.Mico[1] == "" {
		return nil, errLogin
	}
	return &Cloud{http: newHTTP(), auth: s}, nil
}

func saveSession(path string, s session) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".xiaomi-session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func request(ctx context.Context, method, address string, form url.Values) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errProtocol
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return req, nil
}

type httpStatus int

func (s httpStatus) Error() string { return fmt.Sprintf("Xiaomi HTTP %d", s) }

func exchange(client *http.Client, req *http.Request, out any) error {
	res, err := client.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return req.Context().Err()
		}
		return errConnection
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return httpStatus(res.StatusCode)
	}
	if out == nil {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, responseLimit+1))
	if err != nil || len(b) > responseLimit {
		return errProtocol
	}
	if json.Unmarshal(bytes.TrimPrefix(b, []byte("&&&START&&&")), out) != nil {
		return errProtocol
	}
	return nil
}

func cookie(req *http.Request, name, value string) {
	req.AddCookie(&http.Cookie{Name: name, Value: value})
}

type loginResult struct {
	Code     *int        `json:"code"`
	Callback string      `json:"callback"`
	QS       string      `json:"qs"`
	Location string      `json:"location"`
	Nonce    json.Number `json:"nonce"`
	Security string      `json:"ssecurity"`
	User     json.Number `json:"userId"`
	Pass     string      `json:"passToken"`
}

func lookupService(ctx context.Context, client *http.Client, s session, sid string) (loginResult, error) {
	req, _ := request(ctx, "GET", accountOrigin+"/pass/serviceLogin?_json=true&sid="+url.QueryEscape(sid), nil)
	cookie(req, "deviceId", s.Device)
	cookie(req, "sdkVersion", "3.9")
	if s.Pass != "" {
		cookie(req, "userId", s.User.String())
		cookie(req, "passToken", s.Pass)
	}
	var reply loginResult
	err := exchange(client, req, &reply)
	return reply, err
}

// The callback carries a ticket. Only send it to the service that issued the challenge.
func trusted(address string, hosts ...string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err == nil && u.Scheme == "https" && u.User == nil {
		for _, host := range hosts {
			if u.Host == host || strings.HasPrefix(host, ".") && strings.HasSuffix(u.Host, host) {
				return u, nil
			}
		}
	}
	return nil, errProtocol
}

func serviceToken(ctx context.Context, client *http.Client, s session, sid string) ([]string, error) {
	reply, err := lookupService(ctx, client, s, sid)
	if err != nil {
		return nil, err
	}
	if reply.Code == nil || *reply.Code != 0 || reply.Security == "" || reply.Nonce == "" || reply.User != s.User {
		return nil, errLogin
	}
	hosts := []string{"api2.mina.mi.com"}
	if sid == "i.ai.mi.com" {
		hosts = []string{"i.ai.mi.com"}
	}
	u, err := trusted(reply.Location, hosts...)
	if err != nil {
		return nil, err
	}
	sign := sha1.Sum([]byte("nonce=" + reply.Nonce.String() + "&" + reply.Security))
	q := u.Query()
	q.Set("clientSign", base64.StdEncoding.EncodeToString(sign[:]))
	u.RawQuery = q.Encode()
	req, _ := request(ctx, "GET", u.String(), nil)
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("Xiaomi service authorization failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		return nil, httpStatus(res.StatusCode)
	}
	for _, c := range res.Cookies() {
		if c.Name == "serviceToken" && c.Value != "" {
			return []string{reply.Security, c.Value}, nil
		}
	}
	return nil, errLogin
}

func privateHTTP(client *http.Client) *http.Client {
	c := *client
	c.Jar, _ = cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	return &c
}

// Login presents the official QR image, then waits for the owner to approve on their phone.
func Login(ctx context.Context, path string, show func(string) error) error {
	return login(ctx, newHTTP(), path, show)
}

func login(ctx context.Context, transport *http.Client, path string, show func(string) error) error {
	client := privateHTTP(transport)
	s := session{Device: strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:16])}
	init, err := lookupService(ctx, client, s, "micoapi")
	if err != nil {
		return err
	}
	if init.QS == "" || init.Callback == "" {
		return errProtocol
	}
	params := url.Values{"qs": {init.QS}, "callback": {init.Callback}, "sid": {"micoapi"}, "_qrsize": {"480"}, "_hasLogo": {"false"}, "_locale": {"zh_CN"}, "_dc": {strconv.FormatInt(time.Now().UnixMilli(), 10)}}
	req, _ := request(ctx, "GET", accountOrigin+"/longPolling/loginUrl?"+params.Encode(), nil)
	cookie(req, "deviceId", s.Device)
	var challenge struct {
		QR, LP  string
		Timeout int
	}
	if err := exchange(client, req, &challenge); err != nil {
		return err
	}
	qr, err := trusted(challenge.QR, "account.xiaomi.com")
	if err != nil {
		return err
	}
	poll, err := trusted(challenge.LP, "account.xiaomi.com", "lp.account.xiaomi.com", ".lp.account.xiaomi.com")
	if err != nil {
		return err
	}
	req, _ = request(ctx, "GET", qr.String(), nil)
	res, err := client.Do(req)
	if err != nil {
		return errors.New("could not download the Xiaomi login QR code")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || res.StatusCode != 200 || http.DetectContentType(data) != "image/png" {
		return errProtocol
	}
	img, err := os.CreateTemp("", "multica-xiaomi-*.png")
	if err != nil {
		return err
	}
	defer os.Remove(img.Name())
	_, err = img.Write(data)
	closeErr := img.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := show(img.Name()); err != nil {
		return err
	}
	timeout := challenge.Timeout
	if timeout <= 0 || timeout > 300 {
		timeout = 300
	}
	pollCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	client.Timeout = 65 * time.Second
	approved, err := waitForApproval(pollCtx, client, poll)
	if err != nil {
		return err
	}
	if (approved.Code != nil && *approved.Code != 0) || approved.User == "" || approved.Pass == "" {
		return errors.New("Xiaomi login was not approved; run multica xiaomi login again")
	}
	s.User, s.Pass = approved.User, approved.Pass
	client.Timeout = transport.Timeout
	s.Mico, err = serviceToken(ctx, client, s, "micoapi")
	if err != nil {
		return err
	}
	return saveSession(path, s)
}

func waitForApproval(ctx context.Context, client *http.Client, poll *url.URL) (loginResult, error) {
	delay := time.Second
	for {
		var approved loginResult
		req, _ := request(ctx, "GET", poll.String(), nil)
		err := exchange(client, req, &approved)
		switch err {
		case errConnection, httpStatus(408), httpStatus(502), httpStatus(503), httpStatus(504):
			if err := pause(ctx, delay); err != nil {
				return approved, err
			}
			delay = min(4*time.Second, 2*delay)
		default:
			return approved, err
		}
	}
}
