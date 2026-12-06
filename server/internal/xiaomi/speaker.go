package xiaomi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type device struct {
	ID       string `json:"deviceID"`
	Hardware string `json:"hardware"`
	Name     string `json:"name"`
	MIoT     scalar `json:"miotDID"`
}

func (d device) key() string { sum := sha256.Sum256([]byte(d.ID)); return hex.EncodeToString(sum[:]) }

// Device and skill identifiers can be strings or JSON integers.
type scalar string

func (s *scalar) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = scalar(v)
		return nil
	}
	if _, err := strconv.ParseUint(string(b), 10, 64); err != nil {
		return errProtocol
	}
	*s = scalar(b)
	return nil
}

type envelope struct {
	Code    *int
	Message string
	Data    json.RawMessage
}

type record struct {
	Time             int64
	Query, RequestID string
	DeviceID         *string `json:"deviceId"`
	DeviceIDAlt      *string `json:"deviceID"`
	Answers          []struct{ TTS struct{ Text string } }
}

func (c *Cloud) snapshot() session { c.mu.Lock(); defer c.mu.Unlock(); return c.auth }

func (c *Cloud) renew(ctx context.Context, used string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.auth.Mico[1] != used {
		return nil
	}
	tokens, err := serviceToken(ctx, c.http, c.auth, "micoapi")
	if err == nil {
		c.auth.Mico = tokens
	}
	return err
}

func (c *Cloud) mina(ctx context.Context, address string, form url.Values, deviceID string) (json.RawMessage, error) {
	method := "GET"
	if form != nil {
		method = "POST"
	}
	for attempt := 0; attempt < 2; attempt++ {
		s := c.snapshot()
		req, err := request(ctx, method, address, form)
		if err != nil {
			return nil, err
		}
		cookie(req, "userId", s.User.String())
		cookie(req, "serviceToken", s.Mico[1])
		if deviceID != "" {
			cookie(req, "deviceId", deviceID)
		}
		req.Header.Set("User-Agent", "MICO/iOSApp/appStore/6.0.103")
		var reply envelope
		err = exchange(c.http, req, &reply)
		denied := errors.Is(err, httpStatus(401)) || err == nil && reply.Code != nil && *reply.Code != 0 && strings.Contains(strings.ToLower(reply.Message), "auth")
		if denied {
			if attempt != 0 {
				return nil, errLogin
			}
			if err := c.renew(ctx, s.Mico[1]); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if reply.Code == nil || *reply.Code != 0 {
			return nil, errProtocol
		}
		return reply.Data, nil
	}
	return nil, errLogin
}

func requestID() string { return "app_ios_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:30] }

func (c *Cloud) discover(ctx context.Context) (map[string]device, error) {
	data, err := c.mina(ctx, minaOrigin+"/admin/v2/device_list?master=0&requestId="+requestID(), nil, "")
	if err != nil {
		return nil, err
	}
	var devices []device
	if json.Unmarshal(data, &devices) != nil || devices == nil {
		return nil, errProtocol
	}
	out := map[string]device{}
	for _, d := range devices {
		if d.Hardware == "OH2P" && d.ID != "" {
			out[d.key()] = d
		}
	}
	return out, nil
}

func (c *Cloud) recent(ctx context.Context, id string) ([]record, error) {
	q := url.Values{"source": {"dialogu"}, "hardware": {"OH2P"}, "timestamp": {strconv.FormatInt(time.Now().UnixMilli(), 10)}, "limit": {"5"}}
	data, err := c.mina(ctx, conversationOrigin+"/device_profile/v2/conversation?"+q.Encode(), nil, id)
	if err != nil {
		return nil, err
	}
	if len(data) > 0 && data[0] == '"' {
		var raw string
		if json.Unmarshal(data, &raw) != nil {
			return nil, errProtocol
		}
		data = []byte(raw)
	}
	var result struct{ Records []json.RawMessage }
	if json.Unmarshal(data, &result) != nil || result.Records == nil || len(result.Records) > 5 {
		return nil, errProtocol
	}
	rows := make([]record, 0, len(result.Records))
	for _, raw := range result.Records {
		if len(raw) == 0 || raw[0] != '{' {
			return nil, errProtocol
		}
		var r record
		if json.Unmarshal(raw, &r) == nil {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

func (c *Cloud) say(ctx context.Context, id, text string) error {
	message, _ := json.Marshal(map[string]string{"text": text})
	data, err := c.mina(ctx, minaOrigin+"/remote/ubus", url.Values{"deviceId": {id}, "method": {"text_to_speech"}, "path": {"mibrain"}, "message": {string(message)}, "requestId": {requestID()}}, "")
	if err != nil {
		return err
	}
	var result struct{ Code *int }
	if len(data) > 0 && (json.Unmarshal(data, &result) != nil || result.Code != nil && *result.Code != 0) {
		return errors.New("Xiaomi declined playback")
	}
	return nil
}
