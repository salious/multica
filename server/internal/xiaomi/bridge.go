package xiaomi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
)

type speaker interface {
	discover(context.Context) (map[string]device, error)
	recent(context.Context, string) ([]record, error)
	training(context.Context, device, string, string, bool) (string, error)
	say(context.Context, string, string) error
}

type bridge struct {
	cloud  speaker
	client *cli.APIClient
	logger *log.Logger
	poll   time.Duration
	timing turnTiming
}

func ValidateClient(client *cli.APIClient) error {
	u, err := url.Parse(client.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid Multica server URL")
	}
	local := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return errors.New("use HTTPS or a loopback Multica server")
	}
	if _, err = uuid.Parse(client.WorkspaceID); err != nil {
		return errors.New("set a workspace with --workspace-id or the signed-in CLI profile")
	}
	if client.Token == "" || strings.HasPrefix(client.Token, cli.TaskTokenPrefix) {
		return errors.New("sign in to Multica with a personal CLI profile")
	}
	return nil
}

func Run(ctx context.Context, client *cli.APIClient, sessionPath, product string, discovery bool, out io.Writer) error {
	if err := ValidateClient(client); err != nil {
		return err
	}
	client.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("unexpected Multica redirect") }
	client.HTTPClient.Timeout = 6 * time.Second
	b := bridge{client: client, logger: log.New(out, "", 0), poll: 600 * time.Millisecond, timing: defaultTiming}
	attempts := map[string]time.Time{}
	delay := time.Second
	for ctx.Err() == nil {
		cloud, err := Open(sessionPath)
		if err != nil {
			return err
		}
		cloud.http.Transport = client.HTTPClient.Transport
		b.cloud = cloud
		started := time.Now()
		if discovery {
			err = b.discoverOnly(ctx)
		} else {
			err = b.listen(ctx, product, attempts)
		}
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			delay = time.Second
			continue
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		b.logger.Printf("Reconnecting in %s: %s", delay, diagnostic(err))
		if pause(ctx, delay) != nil {
			break
		}
		delay = min(delay*2, 30*time.Second)
	}
	return nil
}

// Multica errors can include request/response content. Log only the status.
func diagnostic(err error) string {
	var status *cli.HTTPError
	if errors.As(err, &status) {
		return fmt.Sprintf("Multica HTTP %d", status.StatusCode)
	}
	var mi httpStatus
	if errors.As(err, &mi) {
		return mi.Error()
	}
	if errors.Is(err, errLogin) {
		return errLogin.Error()
	}
	if errors.Is(err, errProtocol) {
		return errProtocol.Error()
	}
	return "request interrupted"
}

func (b *bridge) report(ctx context.Context, devices map[string]device, polled map[string]time.Time, revision string) error {
	type entry struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Listening bool   `json:"listening"`
	}
	inventory := make([]entry, 0, len(devices))
	for key, d := range devices {
		name := d.Name
		if name == "" {
			name = "Xiaomi OH2P"
		}
		inventory = append(inventory, entry{key, name, time.Since(polled[key]) < 15*time.Second})
	}
	return b.client.PostJSON(ctx, "/api/xiaomi/devices", map[string]any{"devices": inventory, "verified_revision": revision}, nil)
}

func (b *bridge) discoverOnly(ctx context.Context) error {
	for {
		devices, err := b.cloud.discover(ctx)
		if err != nil {
			return err
		}
		if err = b.report(ctx, devices, nil, ""); err != nil {
			return err
		}
		b.logger.Print("Discovery reported")
		if err = pause(ctx, 8*time.Second); err != nil {
			return err
		}
	}
}

func (b *bridge) listen(parent context.Context, product string, attempts map[string]time.Time) error {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	devices, err := b.cloud.discover(ctx)
	if err != nil {
		return err
	}
	cursors := map[string]*cursor{}
	dialogs := map[string]*dialog{}
	for key := range devices {
		cursors[key] = &cursor{}
		dialogs[key] = &dialog{}
	}
	polled := map[string]time.Time{}
	var reportAt time.Time
	discoverAt := time.Now().Add(time.Minute)
	verified := map[string]bool{}
	type trained struct {
		revision, state string
		err             error
	}
	trainings := make(chan trained, len(devices))
	inFlight := map[string]bool{}
	for {
		if !time.Now().Before(discoverAt) {
			current, err := b.cloud.discover(ctx)
			if err != nil {
				return err
			}
			if !maps.Equal(devices, current) {
				return nil
			}
			discoverAt = time.Now().Add(time.Minute)
		}
		if len(verified) > 0 || !time.Now().Before(reportAt) {
			var revision string
			for rev := range verified {
				revision = rev
				break
			}
			if err := b.report(ctx, devices, polled, revision); err != nil {
				return err
			}
			delete(verified, revision)
			reportAt = time.Now().Add(8 * time.Second)
		}
		configs, err := channels(ctx, b.client)
		if err != nil {
			return err
		}
		for key, d := range devices {
			routes := map[string]route{}
			for agent, cfg := range configs {
				if cfg.Enabled && cfg.Device == key && cfg.Revision != "" {
					routes[agent] = cfg
				}
			}
			dlg := dialogs[key]
			if len(routes) == 0 {
				dlg.close()
				delete(polled, key)
				cursors[key] = &cursor{}
				continue
			}
			rows, err := b.cloud.recent(ctx, d.ID)
			if err != nil {
				return err
			}
			now := time.Now()
			// Playback can finish while the cloud returns a batch containing a follow-up.
			dlg.refresh(routes, now.UnixMilli())
			if _, ok := polled[key]; !ok {
				reportAt = time.Time{}
			}
			polled[key] = now
			gap, events := cursors[key].batch(rows, d.ID, now.UnixMilli())
			if gap {
				dlg.close()
			}
			for _, e := range events {
				rev := dlg.take(e, routes, now.UnixMilli(), func(agent string, cfg route, session string, e event) (context.CancelFunc, <-chan turnResult) {
					turnCtx, stop := context.WithCancel(ctx)
					done := make(chan turnResult, 1)
					t := voiceTurn{b.client, b.cloud.say, b.logger, b.timing, agent, d.ID, cfg}
					b.logger.Printf("Cloud question received %.2fs", time.Since(time.UnixMilli(e.stamp)).Seconds())
					workers.Go(func() {
						r := t.run(turnCtx, session, e)
						if r.err != nil && turnCtx.Err() == nil {
							b.logger.Printf("Turn interrupted: %s", diagnostic(r.err))
						}
						done <- r
					})
					return stop, done
				})
				if rev != "" && !routes[dlg.agent].Verified {
					verified[rev] = true
				}
			}
			if product == "" {
				continue
			}
			for _, cfg := range routes {
				retry, seen := attempts[cfg.Revision]
				if inFlight[cfg.Revision] || seen && (retry.IsZero() || time.Now().Before(retry)) {
					continue
				}
				inFlight[cfg.Revision] = true
				workers.Go(func() {
					state, err := b.cloud.training(ctx, d, cfg.Alias, product, true)
					select {
					case trainings <- trained{cfg.Revision, state, err}:
					case <-ctx.Done():
					}
				})
			}
		}
		select {
		case tr := <-trainings:
			delete(inFlight, tr.revision)
			if tr.err != nil {
				attempts[tr.revision] = time.Now().Add(time.Minute)
			} else {
				attempts[tr.revision] = time.Time{}
			}
			if tr.state == "configured" {
				b.logger.Print("Private rule configured; awaiting spoken handoff")
			} else {
				b.logger.Print(trainingGuide)
			}
		default:
		}
		if err := pause(ctx, b.poll); err != nil {
			return err
		}
	}
}
