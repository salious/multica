package xiaomi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
)

const trainingGuide = "Open the Xiaomi speaker app, select private training in the skills center, and restrict the rule to the selected speaker."

type trainingSession struct {
	client         *http.Client
	device         device
	alias, product string
}

func (c *Cloud) training(ctx context.Context, d device, alias, product string, create bool) (string, error) {
	if d.MIoT == "" || product == "" {
		return "manual", nil
	}
	t := trainingSession{privateHTTP(c.http), d, alias, product}
	s := c.snapshot()
	token, err := serviceToken(ctx, t.client, s, "i.ai.mi.com")
	if err != nil {
		return "", err
	}
	origin, _ := url.Parse(trainingOrigin)
	for name, value := range map[string]string{"serviceToken": token[1], "userId": s.User.String(), "ai_miot_did": string(d.MIoT), "ai_miot_client_id": product, "ai_client_id": product} {
		t.client.Jar.SetCookies(origin, []*http.Cookie{{Name: name, Value: value, Path: "/", Secure: true}})
	}
	var profile struct{ UserID scalar }
	if err = t.call(ctx, "/api/user/profile", nil, &profile); err != nil {
		return "", err
	}
	if string(profile.UserID) != s.User.String() {
		return "manual", nil
	}
	var privacy struct {
		Result struct{ Agreement json.RawMessage }
	}
	if err = t.call(ctx, "/mico/api/privacy/agreement", nil, &privacy); err != nil {
		return "", err
	}
	if string(privacy.Result.Agreement) != "true" && string(privacy.Result.Agreement) != "1" {
		return "manual", nil
	}
	if err = t.call(ctx, "/mico", nil, nil); err != nil {
		return "", err
	}
	state, err := t.inspect(ctx)
	if err != nil || state != "missing" || !create {
		return state, err
	}
	var detection struct {
		Code   *int
		Result struct{ Result json.RawMessage }
	}
	query := map[string]any{"query": []map[string]string{{"id": strconv.FormatInt(time.Now().UnixMilli(), 10), "value": "帮我找" + alias}}}
	if err = t.call(ctx, "/mico/api/effective/detection?scope=2&sid=0", query, &detection); err != nil {
		return "", err
	}
	if detection.Code == nil || *detection.Code != 0 || (string(detection.Result.Result) != "true" && string(detection.Result.Result) != "1") {
		return "manual", nil
	}
	body := map[string]any{"id": "", "type": "private", "strategy": "default", "scope": 2, "trigger": t.trigger(), "results": []map[string]string{{"type": "text", "value": alias + "已接通，请提问。"}}}
	var res struct{ Code *int }
	if err = t.call(ctx, "/mico/api/skills/v3/", body, &res); err != nil {
		return "", err
	}
	if res.Code == nil || *res.Code != 0 {
		return "manual", nil
	}
	return t.inspect(ctx)
}

func (t trainingSession) call(ctx context.Context, path string, body, out any) error {
	method := "GET"
	var form url.Values
	if body != nil {
		origin, _ := url.Parse(trainingOrigin + path)
		var ph string
		for _, c := range t.client.Jar.Cookies(origin) {
			if c.Name == "i.ai.mi.com_ph" {
				ph = c.Value
			}
		}
		if ph == "" {
			return errors.New(trainingGuide)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		method = "PUT"
		form = url.Values{"data": {string(raw)}, "i.ai.mi.com_ph": {ph}}
	}
	req, err := request(ctx, method, trainingOrigin+path, form)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Origin", trainingOrigin)
		req.Header.Set("Referer", trainingOrigin+"/mico")
	}
	return exchange(t.client, req, out)
}

func (t trainingSession) trigger() map[string]any {
	return map[string]any{"op": "or", "items": []any{map[string]any{"type": "text", "value": "帮我找" + t.alias}}}
}

type skillRule struct {
	Scope      int
	Type       string
	DID, AppID scalar
	Trigger    map[string]any
	Results    []struct{ Type, Value string }
}

func (t trainingSession) inspect(ctx context.Context) (string, error) {
	var list struct {
		Result struct {
			Skills []json.RawMessage
			Count  *int
		}
	}
	if err := t.call(ctx, "/mico/api/skillsList?status=1&limit=100", nil, &list); err != nil {
		return "", err
	}
	if list.Result.Skills == nil || list.Result.Count == nil || len(list.Result.Skills) != *list.Result.Count {
		return "manual", nil
	}
	phrase, _ := json.Marshal("帮我找" + t.alias)
	for _, raw := range list.Result.Skills {
		var item struct{ ID scalar }
		var summary any
		if json.Unmarshal(raw, &item) != nil || item.ID == "" || json.Unmarshal(raw, &summary) != nil {
			return "manual", nil
		}
		// Expand escaped Unicode before matching the trigger in the list projection.
		normalized, _ := json.Marshal(summary)
		if !strings.Contains(string(normalized), string(phrase[1:len(phrase)-1])) {
			continue
		}
		var detail json.RawMessage
		if err := t.call(ctx, "/mico/api/skills/v3/"+url.PathEscape(string(item.ID)), nil, &detail); err != nil {
			return "", err
		}
		for _, key := range []string{"result", "skill"} {
			var obj map[string]json.RawMessage
			if json.Unmarshal(detail, &obj) != nil {
				return "", errProtocol
			}
			if v, ok := obj[key]; ok {
				detail = v
			}
		}
		var rule skillRule
		if json.Unmarshal(detail, &rule) != nil {
			return "", errProtocol
		}
		if rule.Scope == 2 && rule.Type == "private" && (rule.DID == t.device.MIoT || string(rule.DID) == t.device.ID) && string(rule.AppID) == t.product && reflect.DeepEqual(rule.Trigger, t.trigger()) && len(rule.Results) == 1 && rule.Results[0].Type == "text" && strings.TrimRight(rule.Results[0].Value, "。.!！") == t.alias+"已接通，请提问" {
			return "configured", nil
		}
		return "manual", nil
	}
	return "missing", nil
}

func (c *Cloud) Check(ctx context.Context, out io.Writer, alias, product string) error {
	devices, err := c.discover(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Discovered OH2P speakers: %d\n", len(devices))
	if alias != "" {
		for _, d := range devices {
			state, err := c.training(ctx, d, alias, product, false)
			if err != nil {
				return err
			}
			fmt.Fprintln(out, "Private rule:", state)
			if state != "configured" {
				fmt.Fprintln(out, trainingGuide)
			}
		}
	}
	return nil
}
