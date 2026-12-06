package xiaomi

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func compact(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return r
	}, cases.Fold().String(norm.NFKC.String(s)))
}

func clip(s string, max int) string { r := []rune(s); return string(r[:min(max, len(r))]) }

func spoken(s string) string {
	var reply struct {
		Spoken string `json:"spoken_text"`
	}
	raw := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "```json"), "```"))
	if json.Unmarshal([]byte(raw), &reply) == nil && strings.TrimSpace(reply.Spoken) != "" {
		return clip(strings.TrimSpace(reply.Spoken), 160)
	}
	plain := strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(plain) > 160 {
		return clip(plain, 140) + "。详情在聊天里。"
	}
	if plain == "" {
		return "请在聊天中查看结果。"
	}
	return plain
}

type event struct {
	stamp      int64
	query, rid string
	answers    []string
}

type fingerprint struct {
	stamp          int64
	query, answers string
}

type cursor struct {
	floor int64
	seen  []fingerprint
	ids   []string
}

func (c *cursor) batch(rows []record, device string, now int64) (bool, []event) {
	if c.floor == 0 {
		c.floor = now + 1
		return false, nil
	}
	rows = slices.Clone(rows)
	slices.Reverse(rows)
	slices.SortStableFunc(rows, func(a, b record) int { return cmp.Compare(a.Time, b.Time) })
	gap := len(rows) == 5 && rows[0].Time > c.floor
	var events []event
	for _, r := range rows {
		if r.Time < c.floor || r.Time > now || now-r.Time >= 15000 || r.DeviceID != nil && *r.DeviceID != device || r.DeviceIDAlt != nil && *r.DeviceIDAlt != device {
			continue
		}
		q := strings.TrimSpace(r.Query)
		if q == "" || r.RequestID == "" {
			continue
		}
		c.floor = r.Time
		var answers []string
		for _, a := range r.Answers {
			if a.TTS.Text != "" {
				answers = append(answers, compact(a.TTS.Text))
			}
		}
		handoff := strings.HasPrefix(compact(q), "帮我找")
		fp := fingerprint{stamp: r.Time, query: q}
		if handoff {
			encoded, _ := json.Marshal(answers)
			fp.answers = string(encoded)
		}
		if slices.Contains(c.seen, fp) || !handoff && slices.Contains(c.ids, r.RequestID) {
			continue
		}
		c.seen = append(c.seen, fp)
		c.ids = append(c.ids, r.RequestID)
		if len(c.ids) > 64 {
			c.seen = c.seen[1:]
			c.ids = c.ids[1:]
		}
		events = append(events, event{r.Time, q, r.RequestID, answers})
	}
	return gap, events
}

type route struct {
	Device, Alias, Revision string
	Enabled, Verified       bool
}

type dialog struct {
	agent, session  string
	cfg             route
	ready, deadline int64
	echoes          []string
	cancel          context.CancelFunc
	done            <-chan turnResult
}

type turnResult struct {
	session string
	echoes  []string
	ready   int64
	err     error
}

func (d *dialog) close() {
	if d.cancel != nil {
		d.cancel()
	}
	*d = dialog{}
}

func (d *dialog) refresh(routes map[string]route, now int64) {
	if d.agent == "" {
		return
	}
	cfg := routes[d.agent]
	if !cfg.Enabled || cfg.Revision != d.cfg.Revision || cfg.Device != d.cfg.Device {
		d.close()
		return
	}
	select {
	case result := <-d.done:
		d.cancel()
		d.cancel = nil
		d.done = nil
		if result.err != nil {
			d.close()
			return
		}
		d.session = result.session
		d.echoes = append(d.echoes, result.echoes...)
		d.echoes = d.echoes[max(0, len(d.echoes)-8):]
		d.ready = result.ready
		d.deadline = d.ready + 60000
	default:
	}
	if d.deadline != 0 && now >= d.deadline {
		d.close()
	}
}

// The polling goroutine owns the dialog. A cancelled worker only has its old result channel.
func (d *dialog) take(e event, routes map[string]route, now int64, start func(string, route, string, event) (context.CancelFunc, <-chan turnResult)) string {
	q := compact(e.query)
	if strings.HasPrefix(q, "帮我找") {
		d.close()
		for agent, cfg := range routes {
			if cfg.Enabled && q == compact("帮我找"+cfg.Alias) && slices.Contains(e.answers, compact(cfg.Alias+"已接通，请提问")) && now < e.stamp+20000 {
				d.agent, d.cfg, d.ready, d.deadline = agent, cfg, e.stamp, e.stamp+20000
				return cfg.Revision
			}
		}
		return ""
	}
	if d.agent == "" {
		return ""
	}
	if q == "结束对话" || q == "退出" || q == compact("退出"+d.cfg.Alias) {
		d.close()
		return ""
	}
	if d.done != nil || e.stamp <= d.ready || e.stamp >= d.deadline || now >= d.deadline {
		return ""
	}
	if q == "小爱同学" || q == compact(d.cfg.Alias) || q == compact(d.cfg.Alias+"已接通，请提问") {
		return ""
	}
	for _, line := range d.echoes {
		if q == line || utf8.RuneCountInString(q) >= 4 && strings.Contains(line, q) {
			return ""
		}
	}
	d.deadline = 0
	d.cancel, d.done = start(d.agent, d.cfg, d.session, e)
	return ""
}

type turnTiming struct{ ack, release, poll time.Duration }

var defaultTiming = turnTiming{3 * time.Second, 30 * time.Second, 500 * time.Millisecond}

func stage(logger *log.Logger, label string, start time.Time) {
	logger.Printf("%s %.2fs", label, time.Since(start).Seconds())
}
