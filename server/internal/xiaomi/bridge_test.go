package xiaomi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
)

func TestCursor(t *testing.T) {
	var c cursor
	const now int64 = 10000
	r := record{Query: "天气", RequestID: "one", Time: now}
	if _, ev := c.batch([]record{r}, "d", now); len(ev) != 0 {
		t.Fatal("consumed history")
	}
	r.Time++
	other := "other"
	foreign := r
	foreign.DeviceIDAlt = &other
	if _, ev := c.batch([]record{r, foreign}, "d", now+1); len(ev) != 1 {
		t.Fatal("wrong device filter")
	}
	r.RequestID = "amended"
	if _, ev := c.batch([]record{r}, "d", now+1); len(ev) != 0 {
		t.Fatal("replayed amended request ID")
	}
	r.Time++
	r.Query = "帮我找一号"
	r.RequestID = "temporary"
	if _, ev := c.batch([]record{r}, "d", now+2); len(ev) != 1 || len(ev[0].answers) != 0 {
		t.Fatal("provisional handoff")
	}
	var final record
	json.Unmarshal([]byte(`{"time":10002,"requestId":"final","query":"帮我找一号","answers":[{"tts":{"text":"一号已接通，请提问。"}}]}`), &final)
	if _, ev := c.batch([]record{final}, "d", now+3); len(ev) != 1 || !slices.Equal(ev[0].answers, []string{"一号已接通请提问"}) {
		t.Fatal("did not receive amended training reply")
	}
	if _, ev := c.batch([]record{final}, "d", now+4); len(ev) != 0 {
		t.Fatal("replayed final handoff")
	}
	rows := make([]record, 5)
	for i := range rows {
		rows[i] = record{Time: now + int64(10-i), Query: "question", RequestID: fmt.Sprint(i)}
	}
	gap, ev := c.batch(rows, "d", now+10)
	if !gap || len(ev) != 5 || ev[0].stamp >= ev[4].stamp {
		t.Fatal("missed gap or unordered events")
	}
}

func TestDialogAuthorizationAndExpiry(t *testing.T) {
	routes := map[string]route{"a": {Device: "key", Alias: "一号", Revision: "r", Enabled: true}, "b": {Device: "key", Alias: "二号", Revision: "s", Enabled: true}}
	var d dialog
	take := func(q, answer string, now int64) string {
		return d.take(event{now, q, "id", []string{compact(answer)}}, routes, now, func(string, route, string, event) (context.CancelFunc, <-chan turnResult) {
			t.Fatal("unexpected submission")
			return nil, nil
		})
	}
	if take("帮我找一号", "播放音乐", 1) != "" {
		t.Fatal("untrained command")
	}
	take("天气如何", "", 2)
	if take("帮我找一号", "一号已接通，请提问。", 10) != "r" {
		t.Fatal("missing trained handoff")
	}
	take("小爱同学", "", 11)
	take("一号", "", 12)
	take("问题", "", 20010)
	for _, command := range []string{"退出", "帮我找二号"} {
		take("帮我找一号", "一号已接通，请提问。", 20)
		ctx, stop := context.WithCancel(t.Context())
		d.take(event{21, "question", "id", nil}, routes, 21, func(string, route, string, event) (context.CancelFunc, <-chan turnResult) {
			return stop, make(chan turnResult)
		})
		take(command, "二号已接通，请提问。", 22)
		if ctx.Err() == nil || d.session != "" || d.done != nil {
			t.Fatal("old turn retained")
		}
	}
	result := make(chan turnResult, 1)
	result <- turnResult{session: "session", ready: 40, echoes: []string{"这是一句测试回复"}}
	d.done = result
	d.cancel = func() {}
	d.refresh(routes, 41)
	if d.deadline != 60040 || d.session != "session" {
		t.Fatal("follow-up window")
	}
	take("测试回复", "", 41)
	d.refresh(routes, 60040)
	if d.agent != "" {
		t.Fatal("expired session retained")
	}
}

func TestNativeTurn(t *testing.T) {
	for _, mode := range []string{"answer", "retry", "late", "plan", "disabled", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const device = "selected"
				cfg := route{Device: "key", Alias: "禾", Revision: "revision", Enabled: true}
				session, task := uuid.NewString(), uuid.NewString()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				sent := 0
				lateAnswerAt := time.Now().Add(defaultTiming.release + time.Second)
				var lines []string
				client := cli.NewAPIClient("https://multica.example.test", uuid.NewString(), "member")
				client.HTTPClient = fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/chat/sessions":
						var m map[string]string
						json.NewDecoder(r.Body).Decode(&m)
						if m["agent_id"] != "a" || m["xiaomi_revision"] != cfg.Revision {
							t.Error("wrong voice session target")
						}
						json.NewEncoder(w).Encode(map[string]string{"id": session})
					case "/api/chat/sessions/" + session + "/messages":
						if r.Method == "POST" {
							sent++
							var m map[string]string
							json.NewDecoder(r.Body).Decode(&m)
							if m["content"] != "问题" || m["submission_id"] != uuid.NewSHA1(uuid.NameSpaceURL, []byte(device+"/request")).String() {
								t.Error("invalid native submission")
							}
							if mode == "retry" && sent == 1 {
								w.WriteHeader(503)
								return
							}
							json.NewEncoder(w).Encode(map[string]string{"task_id": task})
							return
						}
						if mode == "cancel" {
							cancel()
							<-r.Context().Done()
							return
						}
						if mode == "disabled" || mode == "answer" || mode == "retry" || (mode == "late" && !time.Now().Before(lateAnswerAt)) {
							json.NewEncoder(w).Encode([]map[string]string{{"task_id": task, "role": "assistant", "content": `{"spoken_text":"四","full_text":"二加二等于四。"}`}, {"task_id": "other", "role": "assistant", "content": "wrong"}})
							return
						}
						io.WriteString(w, "[]")
					case "/api/tasks/" + task + "/messages":
						if mode == "plan" {
							io.WriteString(w, `[{"type":"thinking","seq":1,"content":"计划：private"},{"type":"text","seq":2,"content":"计划：核对记录。\n内部"}]`)
						} else {
							io.WriteString(w, "[]")
						}
					case "/api/chat/sessions/" + session + "/pending-task":
						fmt.Fprintf(w, `{"task_id":"other","status":"queued","queued_tasks":[{"task_id":%q,"status":"running"}]}`, task)
					case "/api/xiaomi/channels":
						current := cfg
						current.Enabled = mode != "disabled"
						json.NewEncoder(w).Encode(map[string]any{"channels": map[string]route{"a": current}})
					default:
						t.Error("unexpected Chat request")
					}
				})
				sp := func(ctx context.Context, id, text string) error {
					if id != device {
						t.Error("wrong device")
					}
					lines = append(lines, text)
					return nil
				}
				turn := voiceTurn{client, sp, log.New(io.Discard, "", 0), defaultTiming, "a", device, cfg}
				result := turn.run(ctx, "", event{query: "问题", rid: "request"})
				var want []string
				switch mode {
				case "answer", "retry":
					want = []string{"四"}
				case "late", "plan":
					first := "收到，请稍等。"
					if mode == "plan" {
						first = "计划：核对记录。"
					}
					want = []string{first, "智能体还在处理。后续请在聊天中查看。"}
					time.Sleep(time.Minute)
				}
				wantSends := 1
				if mode == "retry" {
					wantSends = 2
				}
				if !slices.Equal(lines, want) || sent != wantSends {
					t.Fatalf("playback %q; sent %d", lines, sent)
				}
				if len(want) > 0 && (result.err != nil || result.session != session) {
					t.Fatal("lost native session", result.err)
				}
			})
		})
	}
}

// Exercises both HTTP protocols, from a cold conversation cursor to a verified handoff and directed TTS.
func TestListenerProtocol(t *testing.T) {
	for _, mode := range []string{"listen", "follow-up", "failed poll", "discover"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				var reports []bool
				verified := false
				var plays atomic.Int32
				var sessions atomic.Int32
				wantPlays := int32(1)
				if mode == "follow-up" {
					wantPlays = 2
				}
				reads := 0
				session, task := uuid.NewString(), uuid.NewString()
				d := device{ID: "selected", Hardware: "OH2P", MIoT: "24"}
				cfg := route{Device: d.key(), Enabled: true, Revision: "r", Alias: "禾"}
				transport := fixtureHTTP(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/admin/v2/device_list":
						json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []device{d}})
					case "/api/xiaomi/devices":
						var report struct {
							Devices []struct {
								ID        string
								Listening bool
							}
							Verified string `json:"verified_revision"`
						}
						json.NewDecoder(r.Body).Decode(&report)
						if len(report.Devices) != 1 || report.Devices[0].ID != d.key() {
							t.Error("invalid report")
							return
						}
						reports = append(reports, report.Devices[0].Listening)
						if report.Verified == "r" {
							verified = true
						}
						if mode == "discover" || plays.Load() == wantPlays && verified {
							cancel()
						}
						w.WriteHeader(204)
					case "/api/xiaomi/channels":
						json.NewEncoder(w).Encode(map[string]any{"channels": map[string]route{"a": cfg}})
					case "/device_profile/v2/conversation":
						reads++
						if mode == "failed poll" {
							w.WriteHeader(503)
							return
						}
						var rows []map[string]any
						if reads <= 2 {
							now := time.Now().UnixMilli()
							rows = []map[string]any{{"time": now, "query": "问题", "requestId": "question"}, {"time": now - 1, "query": "帮我找禾", "requestId": "handoff", "answers": []any{map[string]any{"tts": map[string]string{"text": "禾已接通，请提问。"}}}}}
						} else if mode == "follow-up" && reads == 3 {
							time.Sleep(time.Second)
							rows = []map[string]any{{"time": time.Now().UnixMilli(), "query": "追问", "requestId": "follow-up"}}
						} else {
							rows = []map[string]any{}
						}
						json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"records": rows}})
					case "/api/chat/sessions":
						sessions.Add(1)
						fmt.Fprintf(w, `{"id":%q}`, session)
					case "/api/chat/sessions/" + session + "/messages":
						if r.Method == "POST" {
							fmt.Fprintf(w, `{"task_id":%q}`, task)
						} else {
							fmt.Fprintf(w, `[{"role":"assistant","task_id":%q,"content":"四"}]`, task)
						}
					case "/remote/ubus":
						if mode == "follow-up" && plays.Load() == 0 {
							time.Sleep(1500 * time.Millisecond)
						}
						if r.FormValue("message") != `{"text":"四"}` || r.FormValue("deviceId") != d.ID {
							t.Error("wrong speaker response")
						}
						plays.Add(1)
						io.WriteString(w, `{"code":0,"data":{"code":0}}`)
					default:
						t.Errorf("unexpected protocol path %s", r.URL.Path)
					}
				})
				cloud := &Cloud{http: transport, auth: fixtureSession()}
				client := cli.NewAPIClient("https://multica.example.test", uuid.NewString(), "member")
				client.HTTPClient = transport
				b := bridge{cloud, client, log.New(io.Discard, "", 0), time.Second, defaultTiming}
				if mode == "discover" {
					b.discoverOnly(ctx)
				} else {
					b.listen(ctx, "", map[string]time.Time{})
				}
				if mode == "listen" || mode == "follow-up" {
					if reads < 2 || plays.Load() != wantPlays || sessions.Load() != 1 || !verified || len(reports) < 2 || !slices.Contains(reports, true) {
						t.Fatal("incomplete handoff", reads, plays.Load(), reports, verified)
					}
				} else if !reflect.DeepEqual(reports, []bool{false}) || plays.Load() != 0 || mode == "discover" && reads != 0 {
					t.Fatal("reported a listener without a successful poll")
				}
			})
		})
	}
}

func TestSpokenUnicode(t *testing.T) {
	if got := spoken(strings.Repeat("长", 170)); got != strings.Repeat("长", 140)+"。详情在聊天里。" {
		t.Fatal("incorrect spoken fallback")
	}
}
