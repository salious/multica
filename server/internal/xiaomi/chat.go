package xiaomi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
)

func channels(ctx context.Context, client *cli.APIClient) (map[string]route, error) {
	var out struct{ Channels map[string]route }
	err := client.GetJSON(ctx, "/api/xiaomi/channels", &out)
	if err == nil && out.Channels == nil {
		err = errors.New("invalid Multica channel response")
	}
	return out.Channels, err
}

type notice struct {
	kind, text, session string
	err                 error
}

type voiceTurn struct {
	client        *cli.APIClient
	speak         func(context.Context, string, string) error
	logger        *log.Logger
	timing        turnTiming
	agent, device string
	cfg           route
}

func (t voiceTurn) read(ctx context.Context, session string, e event, notify func(notice)) error {
	if session == "" {
		var created struct{ ID uuid.UUID }
		err := t.client.PostJSON(ctx, "/api/chat/sessions", map[string]string{"agent_id": t.agent, "xiaomi_revision": t.cfg.Revision, "title": clip(e.query, 80)}, &created)
		if err != nil {
			return err
		}
		if created.ID == uuid.Nil {
			return errors.New("invalid Chat session")
		}
		session = created.ID.String()
	}
	path := "/api/chat/sessions/" + session + "/messages"
	var sent struct {
		Task uuid.UUID `json:"task_id"`
	}
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(t.device+"/"+e.rid))
	body := map[string]string{"content": e.query, "xiaomi_revision": t.cfg.Revision, "submission_id": id.String()}
	err := t.client.PostJSON(ctx, path, body, &sent)
	// Only retry the receipt-backed message submission, using the same session and ID.
	if err != nil && ctx.Err() == nil && retrySubmission(err) {
		if err := pause(ctx, 250*time.Millisecond); err != nil {
			return err
		}
		err = t.client.PostJSON(ctx, path, body, &sent)
	}
	if err != nil {
		return err
	}
	if sent.Task == uuid.Nil {
		return errors.New("invalid Chat task")
	}
	task := sent.Task.String()
	notify(notice{kind: "accepted", text: task, session: session})
	since := 0
	planned := false
	for ctx.Err() == nil {
		var messages []struct {
			Role, Content string
			Task          string `json:"task_id"`
		}
		if err := t.client.GetJSON(ctx, path, &messages); err != nil {
			return err
		}
		for i := len(messages) - 1; i >= 0; i-- {
			m := messages[i]
			if m.Role == "assistant" && m.Task == task {
				notify(notice{kind: "answer", text: spoken(m.Content)})
				return nil
			}
		}
		if !planned {
			var events []struct {
				Type, Content string
				Seq           int
			}
			if err := t.client.GetJSON(ctx, "/api/tasks/"+task+"/messages?since="+strconv.Itoa(since), &events); err != nil {
				return err
			}
			for _, m := range events {
				since = max(since, m.Seq)
				if m.Type == "text" && strings.HasPrefix(m.Content, "计划：") {
					line, _, _ := strings.Cut(m.Content, "\n")
					notify(notice{kind: "plan", text: clip(line, 100)})
					planned = true
					break
				}
			}
		}
		if err := pause(ctx, t.timing.poll); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func retrySubmission(err error) bool {
	var response *cli.HTTPError
	if errors.As(err, &response) {
		return response.StatusCode == 502 || response.StatusCode == 503 || response.StatusCode == 504
	}
	return true
}

func (t voiceTurn) status(ctx context.Context, session, task string) string {
	type pending struct {
		Task   string `json:"task_id"`
		Status string
	}
	var result struct {
		pending
		Queued []pending `json:"queued_tasks"`
	}
	if session != "" && task != "" && t.client.GetJSON(ctx, "/api/chat/sessions/"+session+"/pending-task", &result) == nil {
		for _, p := range append(result.Queued, result.pending) {
			if p.Task != task {
				continue
			}
			switch p.Status {
			case "queued":
				return "问题还在排队。"
			case "running":
				return "智能体还在处理。"
			case "dispatched":
				return "任务已分派。"
			case "waiting_local_directory":
				return "任务正在等待本地目录。"
			default:
				return "这轮还在等待。"
			}
		}
	}
	return "本轮播报已结束。"
}

func (t voiceTurn) run(ctx context.Context, session string, e event) (result turnResult) {
	start := time.Now()
	result.session = session
	cutoff := start.Add(t.timing.release)
	readerCtx, stop := context.WithCancel(ctx)
	notices := make(chan notice, 4)
	finished := make(chan struct{})
	notify := func(n notice) {
		select {
		case notices <- n:
		case <-readerCtx.Done():
		}
	}
	go func() {
		defer close(finished)
		if err := t.read(readerCtx, session, e, notify); err != nil {
			notify(notice{err: err})
		}
	}()
	defer func() { stop(); <-finished; result.ready = time.Now().UnixMilli() }()
	say := func(playCtx context.Context, text string) error {
		routes, err := channels(playCtx, t.client)
		if err != nil {
			return err
		}
		cfg := routes[t.agent]
		if !cfg.Enabled || cfg.Revision != t.cfg.Revision || cfg.Device != t.cfg.Device {
			return errors.New("voice channel changed")
		}
		if err := playCtx.Err(); err != nil {
			return err
		}
		if err := t.speak(playCtx, t.device, text); err != nil {
			return err
		}
		stage(t.logger, "TTS accepted", start)
		result.echoes = append(result.echoes, compact(text))
		return nil
	}
	ack := time.NewTimer(t.timing.ack)
	defer ack.Stop()
	deadline := time.NewTimer(t.timing.release)
	defer deadline.Stop()
	var task string
	window, closeWindow := context.WithDeadline(ctx, cutoff)
	defer closeWindow()
	for ctx.Err() == nil {
		var line string
		var final bool
		if !time.Now().Before(cutoff) {
			stop()
			line = t.status(ctx, result.session, task) + "后续请在聊天中查看。"
			result.err = say(ctx, line)
			stage(t.logger, "playback released", start)
			return
		}
		select {
		case <-ctx.Done():
			result.err = ctx.Err()
			return
		case <-deadline.C:
			continue
		case <-ack.C:
			line = "收到，请稍等。"
		case n := <-notices:
			if n.err != nil {
				result.err = n.err
				return
			}
			if n.kind == "accepted" {
				result.session, task = n.session, n.text
				stage(t.logger, "native chat accepted", start)
				continue
			}
			ack.Stop()
			line = n.text
			final = n.kind == "answer"
			stage(t.logger, fmt.Sprintf("%s received", n.kind), start)
		}
		result.err = say(window, line)
		if window.Err() == context.DeadlineExceeded {
			continue
		}
		if result.err != nil || final {
			return
		}
	}
	result.err = ctx.Err()
	return
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
