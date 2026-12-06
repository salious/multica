package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

type xiaomiDevice struct {
	Listening bool   `json:"listening"`
	ID        string `json:"id"`
	Name      string `json:"name"`
}
type xiaomiChannel struct {
	AliasKey string `json:"alias_key"`
	Device   string `json:"device"`
	Alias    string `json:"alias"`
	Prompt   string `json:"prompt"`
	Revision string `json:"revision,omitempty"`
	Verified bool   `json:"verified"`
}

var xiaomiDeviceID = regexp.MustCompile("^[a-f0-9]{64}$")

func validXiaomiAlias(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= 40 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (h *Handler) ReportXiaomiDevices(w http.ResponseWriter, r *http.Request) {
	ws := ctxWorkspaceID(r.Context())
	user, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var report struct {
		Devices  []xiaomiDevice `json:"devices"`
		Verified string         `json:"verified_revision"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&report) != nil || report.Devices == nil || len(report.Devices) > 64 {
		writeError(w, 400, "invalid device report")
		return
	}
	for _, d := range report.Devices {
		if !xiaomiDeviceID.MatchString(d.ID) || len(d.Name) > 256 {
			writeError(w, 400, "invalid device")
			return
		}
	}
	devices, _ := json.Marshal(report.Devices)
	_, err := h.DB.Exec(r.Context(), `INSERT INTO xiaomi_discovery(workspace_id,user_id,devices) VALUES($1,$2,$3)
      ON CONFLICT(workspace_id,user_id) DO UPDATE SET devices=excluded.devices,reported_at=now()`, ws, user, devices)
	if err == nil && report.Verified != "" {
		_, err = h.DB.Exec(r.Context(), `UPDATE channel_installation SET config=config||'{"verified":true}'::jsonb WHERE workspace_id=$1 AND installer_user_id=$2 AND channel_type='xiaomi' AND config->>'revision'=$3`, ws, user, report.Verified)
	}
	if err != nil {
		writeError(w, 500, "failed to record discovery")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ListXiaomiChannels(w http.ResponseWriter, r *http.Request) {
	ws := ctxWorkspaceID(r.Context())
	user, ok := requireUserID(w, r)
	if !ok {
		return
	}
	devices := json.RawMessage("[]")
	err := h.DB.QueryRow(r.Context(), `SELECT devices FROM xiaomi_discovery WHERE workspace_id=$1 AND user_id=$2 AND reported_at>now()-interval '30 seconds'`, ws, user).Scan(&devices)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 500, "failed to list speakers")
		return
	}
	rows, err := h.DB.Query(r.Context(), `SELECT i.agent_id::text, i.config || jsonb_build_object('enabled', i.status = 'active')
        FROM channel_installation i
        JOIN agent a ON a.id = i.agent_id AND a.workspace_id = i.workspace_id
        WHERE i.workspace_id = $1 AND i.installer_user_id = $2
          AND i.channel_type = 'xiaomi' AND a.archived_at IS NULL`, ws, user)
	if err != nil {
		writeError(w, 500, "failed to list channels")
		return
	}
	defer rows.Close()
	channels := map[string]json.RawMessage{}
	for rows.Next() {
		var id string
		var cfg json.RawMessage
		if rows.Scan(&id, &cfg) != nil {
			writeError(w, 500, "failed to read channel")
			return
		}
		channels[id] = cfg
	}
	if rows.Err() != nil {
		writeError(w, 500, "failed to read channels")
		return
	}
	writeJSON(w, 200, map[string]any{"devices": devices, "channels": channels})
}

func (h *Handler) SaveXiaomiChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	agent, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "agentId"))
	if !ok || !h.canManageAgent(w, r, agent) {
		return
	}
	user := requestUserID(r)
	ws := uuidToString(agent.WorkspaceID)
	if agent.ArchivedAt.Valid || !h.canInvokeAgent(ctx, agent, "member", user, user, ws) {
		writeError(w, 403, "agent unavailable")
		return
	}
	var cfg xiaomiChannel
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&cfg) != nil {
		writeError(w, 400, "invalid configuration")
		return
	}
	cfg.Alias = strings.TrimSpace(cfg.Alias)
	if !xiaomiDeviceID.MatchString(cfg.Device) || !validXiaomiAlias(cfg.Alias) || utf8.RuneCountInString(cfg.Prompt) > 800 {
		writeError(w, 400, "invalid speaker, alias or prompt")
		return
	}
	cfg.AliasKey = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return r
	}, cases.Fold().String(norm.NFKC.String(cfg.Alias)))
	if cfg.AliasKey == "" {
		writeError(w, 400, "invalid alias")
		return
	}
	cfg.Verified = false
	cfg.Revision = uuidToString(dbid.NewV7())
	raw, _ := json.Marshal(cfg)
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, 500, "failed to start configuration")
		return
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,37))`, cfg.Device)
	var available, conflict bool
	if err == nil {
		err = tx.QueryRow(ctx, `SELECT EXISTS (
              SELECT 1 FROM xiaomi_discovery
              WHERE workspace_id = $1 AND user_id = $2 AND reported_at > now() - interval '30 seconds'
                AND devices @> jsonb_build_array(jsonb_build_object('id', $3::text))
            ) OR EXISTS (
              SELECT 1 FROM channel_installation
              WHERE workspace_id = $1 AND installer_user_id = $2 AND agent_id = $4
                AND channel_type = 'xiaomi' AND config->>'device' = $3
            ), EXISTS (
              SELECT 1 FROM channel_installation
              WHERE channel_type = 'xiaomi' AND status = 'active' AND config->>'device' = $3
                AND (workspace_id <> $1 OR installer_user_id <> $2 OR (agent_id <> $4 AND config->>'alias_key' = $5))
            )`, ws, user, cfg.Device, agent.ID, cfg.AliasKey).Scan(&available, &conflict)
	}
	if err != nil {
		writeError(w, 500, "failed to check configuration")
		return
	}
	if !available || conflict {
		writeError(w, 409, "speaker unavailable or alias in use")
		return
	}
	tag, err := tx.Exec(ctx, `INSERT INTO channel_installation(workspace_id,agent_id,channel_type,installer_user_id,config) VALUES($1,$2,'xiaomi',$3,$4)
      ON CONFLICT(workspace_id,agent_id,channel_type) DO UPDATE SET config=excluded.config,updated_at=now(),status='active' WHERE channel_installation.installer_user_id=excluded.installer_user_id`, ws, agent.ID, user, raw)
	if err != nil {
		writeError(w, 500, "failed to save channel")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, 409, "agent already connected")
		return
	}
	if tx.Commit(ctx) != nil {
		writeError(w, 500, "failed to commit configuration")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) DisconnectXiaomiChannel(w http.ResponseWriter, r *http.Request) {
	agent, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "agentId"))
	if !ok {
		return
	}
	_, err := h.DB.Exec(r.Context(), `UPDATE channel_installation SET status='revoked',updated_at=now() WHERE workspace_id=$1 AND agent_id=$2 AND installer_user_id=$3 AND channel_type='xiaomi'`, agent.WorkspaceID, agent.ID, requestUserID(r))
	if err != nil {
		writeError(w, 500, "failed to disconnect channel")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
