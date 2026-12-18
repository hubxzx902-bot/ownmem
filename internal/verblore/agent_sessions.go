package verblore

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

type DeviceSyncStatus struct {
	Device   string   `json:"device"`
	LastSync string   `json:"last_sync"`
	Sessions int      `json:"sessions"`
	Turns    int      `json:"turns"`
	Clients  []string `json:"clients,omitempty"`
}

type SyncStatus struct {
	TotalSessions int                `json:"total_sessions"`
	LastSync      string             `json:"last_sync,omitempty"`
	Devices       []DeviceSyncStatus `json:"devices"`
}

type SessionListInput struct {
	Project          string `json:"project,omitempty" jsonschema:"可选，按项目名筛选"`
	Workspace        string `json:"workspace,omitempty" jsonschema:"可选，按工作区绝对路径筛选"`
	Repo             string `json:"repo,omitempty" jsonschema:"可选，按 Git 仓库名跨设备对齐项目"`
	Remote           string `json:"remote,omitempty" jsonschema:"可选，规范化 Git Remote 指纹，跨操作系统对齐项目"`
	Source           string `json:"source,omitempty" jsonschema:"可选，按平台筛选，多个用英文逗号分隔，如 Codex,Antigravity"`
	Device           string `json:"device,omitempty" jsonschema:"可选，按同步设备名筛选"`
	ExcludeDevice    string `json:"exclude_device,omitempty" jsonschema:"可选，排除指定同步设备名"`
	OtherDevicesOnly bool   `json:"other_devices_only,omitempty" jsonschema:"为 true 时自动排除当前设备，仅列出其他设备的同步会话"`
	ActiveOnly       bool   `json:"active_only,omitempty" jsonschema:"为 true 时仅列出仍有活跃未收尾交接（未 dismiss 且未被新会话接管）的会话"`
	ThreadID         string `json:"thread_id,omitempty" jsonschema:"可选，按连续任务线 thread_id 查看该线的历次跨设备接续"`
	Query            string `json:"query,omitempty" jsonschema:"可选，标题或内容关键词快速筛选"`
	Limit            int    `json:"limit,omitempty" jsonschema:"返回条数，默认 20，最多 100"`
	Offset           int    `json:"offset,omitempty" jsonschema:"分页偏移量，默认 0"`
}

type SessionSummary struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Project       string   `json:"project"`
	Source        string   `json:"source"`
	Device        string   `json:"device,omitempty"`
	Channel       string   `json:"channel,omitempty"`
	Count         int      `json:"count"`
	Files         int      `json:"files,omitempty"`
	Artifacts     []string `json:"artifacts,omitempty"`
	GitBranch     string   `json:"git_branch,omitempty"`
	GitHead       string   `json:"git_head,omitempty"`
	GitDirty      int      `json:"git_dirty,omitempty"`
	ParentMemory  string   `json:"parent_memory,omitempty"`
	ThreadID      string   `json:"thread_id,omitempty"`
	HandoffActive bool     `json:"handoff_active,omitempty"`
	SupersededBy  string   `json:"superseded_by,omitempty"`
	Favorite      bool     `json:"favorite,omitempty"`
	At            string   `json:"at,omitempty"`
	Saved         string   `json:"saved"`
	Preview       string   `json:"preview,omitempty"`
	Link          string   `json:"link"`
}

type SessionList struct {
	ResolvedProject string             `json:"resolved_project,omitempty"`
	Total           int                `json:"total"`
	Devices         []DeviceSyncStatus `json:"devices,omitempty"`
	Sessions        []SessionSummary   `json:"sessions"`
}

func (s *Store) syncStatus(ctx context.Context) (SyncStatus, error) {
	sc := authScopeFromContext(ctx)
	scKey := "sync_status:" + sc.cacheKey()
	if cached, ok := s.readCacheGet(scKey); ok {
		if v, ok2 := cached.(SyncStatus); ok2 {
			return v, nil
		}
	}
	out := SyncStatus{Devices: []DeviceSyncStatus{}}
	scCond, scArgs := scopeSQL(ctx)
	rows, err := s.db.QueryContext(ctx, `SELECT r.device, max(r.created_at), count(DISTINCT r.memory_id), coalesce(sum(r.turns), 0), coalesce(group_concat(DISTINCT m.source), '')
 FROM sync_receipts r
 JOIN memories m ON m.id = r.memory_id
 WHERE m.archived = 0`+scCond+`
 GROUP BY r.device
 ORDER BY max(r.created_at) DESC, r.device`, scArgs...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d DeviceSyncStatus
		var rawClients string
		if err = rows.Scan(&d.Device, &d.LastSync, &d.Sessions, &d.Turns, &rawClients); err != nil {
			rows.Close()
			return out, err
		}
		for _, src := range strings.Split(rawClients, ",") {
			src = strings.TrimSpace(src)
			if src != "" && !slices.Contains(d.Clients, src) {
				d.Clients = append(d.Clients, src)
			}
		}
		slices.Sort(d.Clients)
		out.Devices = append(out.Devices, d)
		if out.LastSync == "" || d.LastSync > out.LastSync {
			out.LastSync = d.LastSync
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	_ = s.db.QueryRowContext(ctx, `SELECT count(DISTINCT fingerprint) FROM memories m WHERE m.archived=0`+scCond, scArgs...).Scan(&out.TotalSessions)
	s.readCacheSet(scKey, out)
	return out, nil
}

// listSessions provides a deterministic, zero-AI session directory across all
// synced devices and tools (Codex, Antigravity, Claude, ChatGPT, Gemini, etc.).
func (s *Store) listSessions(ctx context.Context, base string, in SessionListInput) (SessionList, error) {
	if in.Limit <= 0 {
		in.Limit = 20
	}
	if in.Limit > 100 {
		in.Limit = 100
	}
	if in.Offset < 0 {
		in.Offset = 0
	}
	in.Project = strings.TrimSpace(in.Project)
	in.Workspace = strings.TrimSpace(in.Workspace)
	in.Repo = strings.TrimSpace(in.Repo)
	in.Remote = strings.TrimSpace(in.Remote)
	in.Source = strings.TrimSpace(in.Source)
	in.Device = sanitizeDeviceName(in.Device)
	in.ExcludeDevice = sanitizeDeviceName(in.ExcludeDevice)
	in.ThreadID = strings.TrimSpace(in.ThreadID)
	in.Query = strings.TrimSpace(in.Query)
	if in.OtherDevicesOnly && in.ExcludeDevice == "" {
		in.ExcludeDevice = requestDeviceFromContext(ctx)
	}

	sc := authScopeFromContext(ctx)
	cacheKey := ""
	if rawKey, err := json.Marshal(struct {
		Scope string
		Base  string
		In    SessionListInput
	}{sc.cacheKey(), base, in}); err == nil {
		cacheKey = "sessions:" + string(rawKey)
		if cached, ok := s.readCacheGet(cacheKey); ok {
			if v, ok2 := cached.(SessionList); ok2 {
				return v, nil
			}
		}
	}

	out := SessionList{Sessions: []SessionSummary{}}
	if st, err := s.syncStatus(ctx); err == nil && len(st.Devices) > 0 {
		out.Devices = st.Devices
	}

	resolvedProject := ""
	if in.Project != "" || in.Workspace != "" || in.Repo != "" || in.Remote != "" {
		name, err := s.resolve(OverviewInput{Project: in.Project, Workspace: in.Workspace, Repo: in.Repo, Remote: in.Remote})
		if err != nil {
			return out, err
		}
		if name == "" && (in.Project != "" || in.Workspace != "") {
			return out, nil
		}
		resolvedProject = name
		out.ResolvedProject = name
	}

	cond := "m.archived=0"
	var args []any
	if resolvedProject != "" {
		family := s.projectFamily(resolvedProject)
		if len(family) == 1 {
			cond += " AND m.project=?"
			args = append(args, family[0])
		} else {
			cond += " AND m.project IN (?" + strings.Repeat(",?", len(family)-1) + ")"
			for _, p := range family {
				args = append(args, p)
			}
		}
	}
	cond, args = withSources(cond, args, in.Source)
	if in.Device != "" {
		cond += " AND (EXISTS(SELECT 1 FROM sync_receipts sr WHERE sr.memory_id=m.id AND lower(sr.device)=lower(?)) OR EXISTS(SELECT 1 FROM handoffs h WHERE h.memory=m.id AND lower(h.device)=lower(?)))"
		args = append(args, in.Device, in.Device)
	}
	if in.ExcludeDevice != "" {
		cond += " AND coalesce((SELECT nullif(h.device,'') FROM handoffs h WHERE h.memory=m.id), (SELECT sr.device FROM sync_receipts sr WHERE sr.memory_id=m.id ORDER BY sr.created_at DESC LIMIT 1), '') <> ''"
		cond += " AND lower(coalesce((SELECT nullif(h.device,'') FROM handoffs h WHERE h.memory=m.id), (SELECT sr.device FROM sync_receipts sr WHERE sr.memory_id=m.id ORDER BY sr.created_at DESC LIMIT 1), '')) <> lower(?)"
		args = append(args, in.ExcludeDevice)
	}
	if in.ActiveOnly {
		cond += " AND EXISTS(SELECT 1 FROM handoffs h WHERE h.memory=m.id AND h.dismissed=0 AND h.superseded_by='')"
	}
	if in.ThreadID != "" {
		cond += " AND (m.thread_id=? OR m.id=?)"
		args = append(args, in.ThreadID, in.ThreadID)
	}
	if in.Query != "" {
		like := "%" + strings.ToLower(in.Query) + "%"
		cond += " AND (lower(m.title) LIKE ? OR lower(m.preview) LIKE ? OR lower(m.project) LIKE ?)"
		args = append(args, like, like, like)
	}
	if scCond, scArgs := scopeSQL(ctx); scCond != "" {
		cond += scCond
		args = append(args, scArgs...)
	}

	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM memories m WHERE "+cond, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	if out.Total == 0 {
		if cacheKey != "" {
			s.readCacheSet(cacheKey, out)
		}
		return out, nil
	}

	q := `SELECT m.id, m.title, m.project, m.source, coalesce(m.channel,''), m.count, m.favorite, m.at, m.saved,
 coalesce(nullif(m.preview,''), (SELECT p.passage FROM parts p WHERE p.memory=m.id ORDER BY p.id LIMIT 1), ''),
 coalesce((SELECT nullif(h.device,'') FROM handoffs h WHERE h.memory=m.id), (SELECT sr.device FROM sync_receipts sr WHERE sr.memory_id=m.id ORDER BY sr.created_at DESC LIMIT 1), ''),
 (SELECT count(*) FROM memory_files mf WHERE mf.memory=m.id),
 coalesce(m.git_branch,''), coalesce(m.git_head,''), m.git_dirty,
 coalesce(m.parent_memory,''), coalesce(m.thread_id,''),
 coalesce((SELECT CASE WHEN h.dismissed=0 AND h.superseded_by='' THEN 1 ELSE 0 END FROM handoffs h WHERE h.memory=m.id), 0),
 coalesce((SELECT h.superseded_by FROM handoffs h WHERE h.memory=m.id), ''),
 coalesce((SELECT group_concat(mf.name, ',') FROM memory_files mf WHERE mf.memory=m.id AND (mf.source_path LIKE 'artifact/%' OR lower(mf.name) IN ('task.md','implementation_plan.md','design.md','walkthrough.md'))), '')
 FROM memories m
 WHERE ` + cond + `
 ORDER BY m.saved DESC, m.at DESC, m.id
 LIMIT ? OFFSET ?`
	qArgs := append(append([]any{}, args...), in.Limit, in.Offset)
	rows, err := s.db.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item SessionSummary
		var rawPreview, artRaw string
		var handoffActive int
		if err = rows.Scan(&item.ID, &item.Title, &item.Project, &item.Source, &item.Channel, &item.Count, &item.Favorite, &item.At, &item.Saved, &rawPreview, &item.Device, &item.Files, &item.GitBranch, &item.GitHead, &item.GitDirty, &item.ParentMemory, &item.ThreadID, &handoffActive, &item.SupersededBy, &artRaw); err != nil {
			return out, err
		}
		item.HandoffActive = handoffActive > 0
		if artRaw != "" {
			for _, a := range strings.Split(artRaw, ",") {
				a = strings.TrimSpace(a)
				if a != "" && !slices.Contains(item.Artifacts, a) {
					item.Artifacts = append(item.Artifacts, a)
				}
			}
		}
		item.Preview = preview(rawPreview, in.Query)
		item.Link = link(base, item.ID, 0, 0)
		out.Sessions = append(out.Sessions, item)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if cacheKey != "" {
		s.readCacheSet(cacheKey, out)
	}
	return out, nil
}
