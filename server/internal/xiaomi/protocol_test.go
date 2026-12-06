package xiaomi

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func fixtureHTTP(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	client := newHTTP()
	client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		w := httptest.NewRecorder()
		handler(w, req)
		res := w.Result()
		res.Request = req
		return res, nil
	})
	return client
}

func cookies(t *testing.T, r *http.Request, want map[string]string) {
	t.Helper()
	for key, value := range want {
		c, err := r.Cookie(key)
		if err != nil || c.Value != value {
			t.Errorf("incorrect cookie %s", key)
		}
	}
}

func fixtureSession() session {
	return session{Device: "client", User: "42", Pass: "fixture-pass", Mico: []string{"security", "old"}}
}

func ticket(w http.ResponseWriter, host string) {
	fmt.Fprintf(w, `&&&START&&&{"code":0,"location":"https://%s/sts?ticket=fixture","nonce":1234567890123456789,"ssecurity":"security","userId":42}`, host)
}

func TestQRLogin(t *testing.T) {
	for _, mode := range []string{"approved", "denied", "untrusted poll", "failed callback"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session")
			os.WriteFile(path, []byte("existing"), 0600)
			var qr string
			client := fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/pass/serviceLogin":
					if _, err := r.Cookie("passToken"); err != nil {
						io.WriteString(w, `&&&START&&&{"code":70016,"callback":"https://api2.mina.mi.com/sts","qs":"%3Fsid%3Dmicoapi"}`)
						return
					}
					cookies(t, r, map[string]string{"passToken": "approved", "userId": "42"})
					ticket(w, "api2.mina.mi.com")
				case "/longPolling/loginUrl":
					if r.URL.Query().Get("sid") != "micoapi" || r.URL.Query().Get("qs") != "%3Fsid%3Dmicoapi" {
						t.Error("invalid challenge parameters")
					}
					host := "c3.lp.account.xiaomi.com"
					if mode == "untrusted poll" {
						host += ".example.test"
					}
					fmt.Fprintf(w, `{"qr":"https://account.xiaomi.com/image","lp":"https://%s/poll","timeout":60}`, host)
				case "/image":
					w.Write([]byte("\x89PNG\r\n\x1a\n"))
				case "/poll":
					if mode == "denied" {
						io.WriteString(w, `{"code":1,"message":"private fixture"}`)
						return
					}
					io.WriteString(w, `{"userId":"42","passToken":"approved"}`)
				case "/sts":
					if mode == "failed callback" {
						w.WriteHeader(403)
						return
					}
					digest := sha1.Sum([]byte("nonce=1234567890123456789&security"))
					if r.URL.Query().Get("clientSign") != base64.StdEncoding.EncodeToString(digest[:]) {
						t.Error("invalid service signature")
					}
					http.SetCookie(w, &http.Cookie{Name: "serviceToken", Value: "new"})
				default:
					t.Errorf("unexpected request path")
				}
			})
			err := login(t.Context(), client, path, func(name string) error {
				qr = name
				info, err := os.Stat(name)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Error("QR is not private")
				}
				return nil
			})
			if qr != "" {
				if _, err := os.Stat(qr); !os.IsNotExist(err) {
					t.Fatal("QR retained")
				}
			}
			if mode != "approved" {
				if err == nil || strings.Contains(err.Error(), "private fixture") {
					t.Fatal("expected a safe rejection")
				}
				raw, _ := os.ReadFile(path)
				if string(raw) != "existing" {
					t.Fatal("previous session overwritten")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := Open(path)
			if err != nil || c.auth.Mico[1] != "new" || c.auth.Pass != "approved" {
				t.Fatal("invalid saved session")
			}
			info, _ := os.Stat(path)
			if info.Mode().Perm() != 0600 {
				t.Fatal("session permissions")
			}
		})
	}
}

func TestSpeakerProtocol(t *testing.T) {
	var reads, auth, play int
	cloud := Cloud{auth: fixtureSession(), http: fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/v2/device_list":
			reads++
			if r.URL.Query().Get("master") != "0" || r.URL.Query().Get("requestId") == "" {
				t.Error("invalid discovery parameters")
			}
			if reads == 1 {
				w.WriteHeader(401)
				return
			}
			cookies(t, r, map[string]string{"serviceToken": "new", "userId": "42"})
			io.WriteString(w, `{"code":0,"data":[{"deviceID":"other","hardware":"OH2"},{"deviceID":"selected","hardware":"OH2P","miotDID":24}]}`)
		case "/pass/serviceLogin":
			auth++
			ticket(w, "api2.mina.mi.com")
		case "/sts":
			http.SetCookie(w, &http.Cookie{Name: "serviceToken", Value: "new"})
		case "/device_profile/v2/conversation":
			if r.URL.Query().Get("limit") != "5" || r.URL.Query().Get("source") != "dialogu" || r.URL.Query().Get("hardware") != "OH2P" {
				t.Error("invalid query scope")
			}
			cookies(t, r, map[string]string{"deviceId": "selected", "serviceToken": "new"})
			io.WriteString(w, `{"code":0,"data":"{\"records\":[{\"query\":\"test\",\"time\":120,\"requestId\":\"one\"}]}"}`)
		case "/remote/ubus":
			play++
			if r.Method != "POST" || r.FormValue("deviceId") != "selected" || r.FormValue("method") != "text_to_speech" || r.FormValue("path") != "mibrain" || r.FormValue("message") != `{"text":"four"}` {
				t.Error("invalid ubus request")
			}
			w.WriteHeader(503)
			io.WriteString(w, "private body")
		default:
			t.Error("unexpected route")
		}
	})}
	ctx := t.Context()
	devices, err := cloud.discover(ctx)
	if err != nil || len(devices) != 1 || auth != 1 || reads != 2 {
		t.Fatalf("discovery %v, renewals %d, reads %d", err, auth, reads)
	}
	for key, d := range devices {
		if key != d.key() || d.MIoT != "24" {
			t.Fatal("device identity")
		}
	}
	rows, err := cloud.recent(ctx, "selected")
	if err != nil || len(rows) != 1 || rows[0].RequestID != "one" {
		t.Fatal("conversation decode", err)
	}
	err = cloud.say(ctx, "selected", "four")
	if !errors.Is(err, httpStatus(503)) || play != 1 {
		t.Fatal("ambiguous playback must only be sent once")
	}
}

func TestInvalidConversation(t *testing.T) {
	for _, raw := range []string{`{}`, `{"code":0,"data":{}}`, `{"code":0,"data":{"records":[null]}}`, `{"code":0,"data":{"records":[{},{},{},{},{},{}]}}`} {
		c := Cloud{auth: fixtureSession(), http: fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, raw) })}
		if _, err := c.recent(t.Context(), "selected"); err == nil {
			t.Errorf("accepted invalid response")
		}
	}
}

func TestPrivateTraining(t *testing.T) {
	for _, mode := range []string{"configured", "read only", "create", "conflict", "wrong device", "wrong product", "wrong reply", "no consent", "partial list", "no csrf"} {
		t.Run(mode, func(t *testing.T) {
			created := false
			writes := 0
			c := Cloud{auth: fixtureSession(), http: fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/pass/serviceLogin":
					if r.URL.Query().Get("sid") != "i.ai.mi.com" {
						t.Error("wrong service")
					}
					ticket(w, "i.ai.mi.com")
				case "/sts":
					http.SetCookie(w, &http.Cookie{Name: "serviceToken", Value: "training", Path: "/"})
					if mode != "no csrf" {
						http.SetCookie(w, &http.Cookie{Name: "i.ai.mi.com_ph", Value: "csrf", Path: "/"})
					}
				case "/api/user/profile":
					cookies(t, r, map[string]string{"serviceToken": "training", "ai_miot_did": "24", "ai_miot_client_id": "12", "ai_client_id": "12", "userId": "42"})
					io.WriteString(w, `{"userId":"42"}`)
				case "/mico/api/privacy/agreement":
					fmt.Fprintf(w, `{"result":{"agreement":%t}}`, mode != "no consent")
				case "/mico":
				case "/mico/api/skillsList":
					if mode == "configured" || strings.HasPrefix(mode, "wrong") || created {
						io.WriteString(w, `{"result":{"skills":[{"id":3,"title":"帮我找禾"}],"count":1}}`)
					} else if mode == "partial list" {
						io.WriteString(w, `{"result":{"skills":[],"count":2}}`)
					} else {
						io.WriteString(w, `{"result":{"skills":[],"count":0}}`)
					}
				case "/mico/api/skills/v3/3":
					d, p, line := "24", "12", "禾已接通，请提问！"
					if mode == "wrong device" {
						d = "unknown"
					}
					if mode == "wrong product" {
						p = "13"
					}
					if mode == "wrong reply" {
						line = "play"
					}
					fmt.Fprintf(w, `{"result":{"skill":{"did":%q,"appid":%q,"scope":2,"type":"private","trigger":{"op":"or","items":[{"type":"text","value":"帮我找禾"}]},"results":[{"type":"text","value":%q}]}}}`, d, p, line)
				case "/mico/api/effective/detection", "/mico/api/skills/v3/":
					writes++
					if r.Method != "PUT" || r.FormValue("i.ai.mi.com_ph") != "csrf" || r.Header.Get("Origin") != trainingOrigin {
						t.Error("invalid write authorization")
					}
					if mode == "conflict" {
						io.WriteString(w, `{"code":0,"result":{"result":false,"detail":[]}}`)
						return
					}
					if r.URL.Path == "/mico/api/skills/v3/" {
						var body skillRule
						if json.Unmarshal([]byte(r.FormValue("data")), &body) != nil || body.Type != "private" || body.Scope != 2 {
							t.Error("invalid rule creation")
						}
						created = true
					}
					io.WriteString(w, `{"code":0,"result":{"result":true}}`)
				default:
					t.Error("unexpected training path")
				}
			})}
			state, err := c.training(t.Context(), device{ID: "selected", MIoT: "24"}, "禾", "12", mode != "read only")
			want := "manual"
			count := 0
			switch mode {
			case "configured":
				want = "configured"
			case "create":
				want = "configured"
				count = 2
			case "read only":
				want = "missing"
			case "conflict":
				count = 1
			case "no csrf":
				if err == nil || writes != 0 {
					t.Fatal("expected training guide before write")
				}
				return
			}
			if err != nil || state != want || writes != count {
				t.Fatalf("state %s, writes %d, err %v", state, writes, err)
			}
		})
	}
}

func TestQRLongPollRetriesWithinExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		poll, _ := url.Parse("https://lp.account.xiaomi.com/poll")
		calls := 0
		client := fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				w.WriteHeader(504)
				return
			}
			io.WriteString(w, `{"userId":42,"passToken":"approved"}`)
		})
		result, err := waitForApproval(t.Context(), client, poll)
		if err != nil || calls != 2 || result.Pass != "approved" {
			t.Fatal("interrupted long poll", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		never := fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
		if _, err := waitForApproval(ctx, never, poll); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("challenge expiry", err)
		}
	})
}
