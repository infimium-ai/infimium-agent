package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/infimium-ai/infimium-agent/rdt/internal/access"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var (
	calDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	sigHexRe  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func ValidateCalendarDate(v string) bool {
	if !calDateRe.MatchString(v) {
		return false
	}
	t, err := time.Parse("2006-01-02", v)
	return err == nil && t.Format("2006-01-02") == v
}

func ValidateTimezone(tz string) (*time.Location, error) {
	if tz == "" || len(tz) > 80 {
		return nil, errors.New("Valid timezone required")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, errors.New("Valid timezone required")
	}
	return loc, nil
}

func DayInZone(ms int64, zone string) string {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	return time.UnixMilli(ms).In(loc).Format("2006-01-02")
}

type CalendarDelegate interface {
	CreateScheduledDraft(task string, sched *ScheduleInput) (*model.Map, error)
	DispatchRegenerate(ctx context.Context, id string, revision int) (*model.Map, error)
	TraceGeneration(ctx context.Context, id string, work func(context.Context) (*model.Map, error)) (*model.Map, error)
	PublishScheduledDraft(id string)
}

type GenerationJob struct {
	ID             string  `json:"id"`
	MapID          string  `json:"map_id"`
	Project        string  `json:"project"`
	Revision       int     `json:"revision"`
	State          string  `json:"state"`
	CreatedAt      int64   `json:"created_at"`
	FinishedAt     *int64  `json:"finished_at"`
	OwnerPID       int     `json:"owner_pid"`
	ExpiresAt      int64   `json:"expires_at"`
	Error          *string `json:"error"`
	Phase          string  `json:"phase,omitempty"`
	PhaseUpdatedAt *int64  `json:"phaseUpdatedAt,omitempty"`
}

type CalendarItem struct {
	ID          string                `json:"id"`
	Project     string                `json:"project"`
	Revision    int                   `json:"revision"`
	MapRevision int                   `json:"mapRevision"`
	Title       string                `json:"title"`
	Date        *string               `json:"date"`
	Timezone    string                `json:"timezone"`
	Archived    bool                  `json:"archived"`
	Generation  *model.GenerationInfo `json:"generation"`
	Approved    bool                  `json:"approved"`
	Total       int                   `json:"total"`
	Completed   int                   `json:"completed"`
	State       string                `json:"state"`
	Job         *GenerationJob        `json:"job"`
}

type CalendarService struct {
	store      *MapStore
	db         *sql.DB
	root       string
	access     *access.Controller
	hasPlanner bool
	mu         sync.Mutex
	ownedJobs  map[string]bool
	closed     bool
	wg         sync.WaitGroup
}

func NewCalendarService(st *MapStore, root string, acc *access.Controller, hasPlanner bool) *CalendarService {
	return &CalendarService{
		store:      st,
		db:         st.DB(),
		root:       root,
		access:     acc,
		hasPlanner: hasPlanner,
		ownedJobs:  map[string]bool{},
	}
}

func (c *CalendarService) Close() {
	c.mu.Lock()
	c.closed = true
	ids := make([]string, 0, len(c.ownedJobs))
	for id := range c.ownedJobs {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	now := time.Now().UnixMilli()
	for _, id := range ids {
		_, _ = c.db.Exec(`UPDATE premium_generation_jobs SET state='interrupted',error='Local service stopped. Retry generation.',finished_at=? WHERE id=? AND state IN ('queued','running')`, now, id)
	}
}

func (c *CalendarService) Recover() {
	rows, err := c.db.Query(`SELECT id,owner_pid,expires_at FROM premium_generation_jobs WHERE project=? AND state IN ('queued','running')`, c.root)
	if err != nil {
		return
	}
	type jRow struct {
		id      string
		pid     int
		expires int64
	}
	var stale []jRow
	now := time.Now().UnixMilli()
	for rows.Next() {
		var r jRow
		if rows.Scan(&r.id, &r.pid, &r.expires) == nil {
			alive := r.pid > 0 && (syscall.Kill(r.pid, 0) == nil || errors.Is(syscall.Kill(r.pid, 0), syscall.EPERM))
			if !alive || r.expires < now {
				stale = append(stale, r)
			}
		}
	}
	rows.Close()
	for _, r := range stale {
		_, _ = c.db.Exec(`UPDATE premium_generation_jobs SET state='interrupted',error='Generation interrupted. Retry explicitly.',finished_at=? WHERE id=? AND state IN ('queued','running')`, now, r.id)
	}
}

func (c *CalendarService) Phase(id string, revision int, phase string) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return
	}
	_, _ = c.db.Exec(`INSERT INTO premium_generation_progress VALUES(?,?,?,?) ON CONFLICT(map_id,revision) DO UPDATE SET phase=excluded.phase,updated_at=excluded.updated_at`, id, revision, phase, time.Now().UnixMilli())
}

func (c *CalendarService) Job(id string) (*GenerationJob, error) {
	var j GenerationJob
	var fin sql.NullInt64
	var errCol sql.NullString
	err := c.db.QueryRow(`SELECT id,map_id,project,revision,state,created_at,finished_at,owner_pid,expires_at,error FROM premium_generation_jobs WHERE id=? AND project=?`, id, c.root).
		Scan(&j.ID, &j.MapID, &j.Project, &j.Revision, &j.State, &j.CreatedAt, &fin, &j.OwnerPID, &j.ExpiresAt, &errCol)
	if err != nil {
		return nil, errors.New("Generation job not found in this project.")
	}
	if fin.Valid {
		v := fin.Int64
		j.FinishedAt = &v
	}
	if errCol.Valid {
		s := errCol.String
		j.Error = &s
	}
	var phase sql.NullString
	var pUpd sql.NullInt64
	if err := c.db.QueryRow(`SELECT phase,updated_at FROM premium_generation_progress WHERE map_id=? AND revision=?`, j.MapID, j.Revision).Scan(&phase, &pUpd); err == nil {
		if phase.Valid {
			j.Phase = phase.String
		}
		if pUpd.Valid {
			v := pUpd.Int64
			j.PhaseUpdatedAt = &v
		}
	}
	return &j, nil
}

type schedJoinRow struct {
	mapID         string
	project       string
	revision      int
	scheduledDate sql.NullString
	timezone      string
	archived      int
	body          string
}

func (c *CalendarService) Item(id string) (*CalendarItem, error) {
	var r schedJoinRow
	err := c.db.QueryRow(`SELECT s.map_id,s.project,s.revision,s.scheduled_date,s.timezone,s.archived,m.body FROM premium_schedule s JOIN maps m ON m.id=s.map_id AND m.project=s.project WHERE s.map_id=? AND s.project=?`, id, c.root).
		Scan(&r.mapID, &r.project, &r.revision, &r.scheduledDate, &r.timezone, &r.archived, &r.body)
	if err != nil {
		return nil, errors.New("Scheduled roadmap not found in this project.")
	}
	return c.present(r), nil
}

func (c *CalendarService) present(r schedJoinRow) *CalendarItem {
	var m model.Map
	_ = json.Unmarshal([]byte(r.body), &m)
	completed := 0
	inProgress := false
	for _, t := range m.Tasks {
		if t.State == "reported-complete" {
			completed++
		}
		if t.State == "in-progress" {
			inProgress = true
		}
	}
	var job *GenerationJob
	var latestID, latestState string
	var latestRev int
	if err := c.db.QueryRow(`SELECT id,revision,state FROM premium_generation_jobs WHERE map_id=? ORDER BY created_at DESC,id DESC LIMIT 1`, r.mapID).Scan(&latestID, &latestRev, &latestState); err == nil {
		match := latestRev == m.Revision ||
			(latestState == "completed" && latestRev == m.Revision-1 && m.Generation != nil && m.Generation.Mode == "local-model") ||
			(latestState == "failed" && m.GenerationAttempt != nil && m.GenerationAttempt.BaseRevision == latestRev)
		if match {
			if j, err := c.Job(latestID); err == nil {
				job = j
			}
		}
	}
	state := "draft"
	if m.Generation != nil && m.Generation.Error != "" {
		state = "needs-attention"
	} else if len(m.Tasks) > 0 && completed == len(m.Tasks) {
		state = "reported-complete"
	} else if inProgress {
		state = "in-progress"
	} else if m.Approved {
		state = "approved"
	} else if m.Refined {
		state = "review-required"
	}
	var datePtr *string
	if r.scheduledDate.Valid {
		s := r.scheduledDate.String
		datePtr = &s
	}
	return &CalendarItem{
		ID:          r.mapID,
		Project:     r.project,
		Revision:    r.revision,
		MapRevision: m.Revision,
		Title:       m.Title,
		Date:        datePtr,
		Timezone:    r.timezone,
		Archived:    r.archived != 0,
		Generation:  m.Generation,
		Approved:    m.Approved,
		Total:       len(m.Tasks),
		Completed:   completed,
		State:       state,
		Job:         job,
	}
}

func (c *CalendarService) Due(timezone string) map[string]any {
	day := DayInZone(time.Now().UnixMilli(), timezone)
	rows, err := c.db.Query(`SELECT s.map_id,s.project,s.revision,s.scheduled_date,s.timezone,s.archived,m.body FROM premium_schedule s JOIN maps m ON m.id=s.map_id AND m.project=s.project WHERE s.project=? AND s.archived=0 AND s.scheduled_date=? ORDER BY s.map_id`, c.root, day)
	rawRows := []schedJoinRow{}
	if err == nil {
		for rows.Next() {
			var r schedJoinRow
			if rows.Scan(&r.mapID, &r.project, &r.revision, &r.scheduledDate, &r.timezone, &r.archived, &r.body) == nil {
				rawRows = append(rawRows, r)
			}
		}
		rows.Close()
	}
	items := []*CalendarItem{}
	for _, r := range rawRows {
		var m model.Map
		_ = json.Unmarshal([]byte(r.body), &m)
		started := false
		for _, t := range m.Tasks {
			if t.State != "pending" {
				started = true
				break
			}
		}
		if m.Refined || m.Approved || started {
			continue
		}
		it := c.present(r)
		if it.Job != nil && (it.Job.State == "running" || it.Job.State == "queued") {
			continue
		}
		items = append(items, it)
	}
	sigPairs := make([][]any, len(items))
	for i, it := range items {
		sigPairs[i] = []any{it.ID, it.MapRevision}
	}
	sig := util.HashJSON(sigPairs)
	var savedSig string
	_ = c.db.QueryRow(`SELECT signature FROM premium_reminders WHERE project=? AND day=? AND timezone=?`, c.root, day, timezone).Scan(&savedSig)
	return map[string]any{
		"day":       day,
		"timezone":  timezone,
		"items":     items,
		"signature": sig,
		"dismissed": savedSig == sig,
	}
}

func (c *CalendarService) List(from, to, timezone string, offset, limit int, archived, all, includeBacklog bool) (map[string]any, error) {
	tFrom, err1 := time.Parse("2006-01-02", from)
	tTo, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil {
		return nil, errors.New("Valid calendar date required")
	}
	span := tTo.Sub(tFrom).Hours() / 24
	if span < 0 || span > 370 {
		return nil, errors.New("Date range must be 0-370 days.")
	}
	today := DayInZone(time.Now().UnixMilli(), timezone)
	archInt, allInt, backlogInt := boolInt(archived), boolInt(all), boolInt(includeBacklog)

	rows, err := c.db.Query(`SELECT s.map_id,s.project,s.revision,s.scheduled_date,s.timezone,s.archived,m.body FROM premium_schedule s JOIN maps m ON m.id=s.map_id AND m.project=s.project WHERE s.project=? AND s.archived=? AND (?=1 OR s.scheduled_date BETWEEN ? AND ? OR (?=1 AND s.scheduled_date IS NULL)) ORDER BY s.scheduled_date IS NULL,s.scheduled_date,m.updated_at DESC,s.map_id LIMIT ? OFFSET ?`,
		c.root, archInt, allInt, from, to, backlogInt, limit, offset)
	if err != nil {
		return nil, err
	}
	rawList := []schedJoinRow{}
	for rows.Next() {
		var r schedJoinRow
		if rows.Scan(&r.mapID, &r.project, &r.revision, &r.scheduledDate, &r.timezone, &r.archived, &r.body) == nil {
			rawList = append(rawList, r)
		}
	}
	rows.Close()
	items := make([]*CalendarItem, 0, len(rawList))
	for _, r := range rawList {
		items = append(items, c.present(r))
	}

	var total int
	_ = c.db.QueryRow(`SELECT count(*) FROM premium_schedule WHERE project=? AND archived=? AND (?=1 OR scheduled_date BETWEEN ? AND ? OR (?=1 AND scheduled_date IS NULL))`,
		c.root, archInt, allInt, from, to, backlogInt).Scan(&total)

	days := []map[string]any{}
	if dRows, err := c.db.Query(`SELECT scheduled_date,count(*) FROM premium_schedule WHERE project=? AND archived=0 AND scheduled_date BETWEEN ? AND ? GROUP BY scheduled_date`, c.root, from, to); err == nil {
		for dRows.Next() {
			var d string
			var cnt int
			if dRows.Scan(&d, &cnt) == nil {
				days = append(days, map[string]any{"date": d, "count": cnt})
			}
		}
		dRows.Close()
	}

	var overdue int
	_ = c.db.QueryRow(`SELECT count(*) FROM premium_schedule s JOIN maps m ON m.id=s.map_id WHERE s.project=? AND s.archived=0 AND s.scheduled_date<? AND NOT (json_array_length(m.body,'$.tasks')>0 AND NOT EXISTS(SELECT 1 FROM json_each(m.body,'$.tasks') WHERE json_extract(value,'$.state')!='reported-complete'))`, c.root, today).Scan(&overdue)

	actByDay := map[string]map[string]bool{}
	actLimited := false
	if aRows, err := c.db.Query(`SELECT map_id,occurred_at FROM premium_activity WHERE project=? AND occurred_at>=? AND occurred_at<? ORDER BY occurred_at LIMIT 50001`, c.root, tFrom.UnixMilli()-86400000, tTo.UnixMilli()+2*86400000); err == nil {
		count := 0
		for aRows.Next() {
			var mid string
			var ts int64
			if aRows.Scan(&mid, &ts) == nil {
				count++
				if count > 50000 {
					actLimited = true
					break
				}
				day := DayInZone(ts, timezone)
				if day < from || day > to {
					continue
				}
				if actByDay[day] == nil {
					actByDay[day] = map[string]bool{}
				}
				actByDay[day][mid] = true
			}
		}
		aRows.Close()
	}
	actDays := make([]string, 0, len(actByDay))
	for d := range actByDay {
		actDays = append(actDays, d)
	}
	sort.Strings(actDays)
	activity := make([]map[string]any, len(actDays))
	for i, d := range actDays {
		activity[i] = map[string]any{"date": d, "count": len(actByDay[d])}
	}

	dash := map[string]int{"dueIntents": 0, "plansToReview": 0, "inProgress": 0, "needsAttention": 0}
	if bRows, err := c.db.Query(`SELECT s.scheduled_date,s.timezone,m.body FROM premium_schedule s JOIN maps m ON m.id=s.map_id AND m.project=s.project WHERE s.project=? AND s.archived=0`, c.root); err == nil {
		nowMs := time.Now().UnixMilli()
		for bRows.Next() {
			var sd sql.NullString
			var tz, body string
			if bRows.Scan(&sd, &tz, &body) != nil {
				continue
			}
			var m model.Map
			_ = json.Unmarshal([]byte(body), &m)
			allComp := len(m.Tasks) > 0
			anyInProg := false
			for _, t := range m.Tasks {
				if t.State != "reported-complete" {
					allComp = false
				}
				if t.State == "in-progress" {
					anyInProg = true
				}
			}
			if allComp {
				continue
			}
			if m.Generation != nil && m.Generation.Error != "" {
				dash["needsAttention"]++
				continue
			}
			if anyInProg {
				dash["inProgress"]++
			} else if m.Refined && !m.Approved {
				dash["plansToReview"]++
			} else if !m.Refined && !m.Approved && sd.Valid && sd.String <= DayInZone(nowMs, tz) {
				dash["dueIntents"]++
			}
		}
		bRows.Close()
	}

	var nextOffset any
	if offset+len(items) < total {
		nextOffset = offset + len(items)
	}
	return map[string]any{
		"project":         c.root,
		"today":           today,
		"timezone":        timezone,
		"items":           items,
		"total":           total,
		"nextOffset":      nextOffset,
		"days":            days,
		"activity":        activity,
		"activityLimited": actLimited,
		"overdue":         overdue,
		"dashboard":       dash,
		"syncedAt":        time.Now().UnixMilli(),
	}, nil
}

func (c *CalendarService) RunDue(delegate CalendarDelegate, nowMs int64) any {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed || !c.hasPlanner {
		return nil
	}
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	c.Recover()
	var active int
	if c.db.QueryRow(`SELECT 1 FROM premium_generation_jobs WHERE project=? AND state IN ('queued','running') LIMIT 1`, c.root).Scan(&active) == nil {
		return nil
	}
	rows, err := c.db.Query(`SELECT s.map_id,s.scheduled_date,s.timezone,m.body,m.revision FROM premium_schedule s JOIN maps m ON m.id=s.map_id AND m.project=s.project WHERE s.project=? AND s.archived=0 AND s.scheduled_date IS NOT NULL ORDER BY s.scheduled_date,s.map_id`, c.root)
	if err != nil {
		return nil
	}
	type cand struct {
		mapID string
		date  string
		tz    string
		body  string
		rev   int
	}
	var cands []cand
	for rows.Next() {
		var r cand
		if rows.Scan(&r.mapID, &r.date, &r.tz, &r.body, &r.rev) == nil {
			cands = append(cands, r)
		}
	}
	rows.Close()

	for _, r := range cands {
		if r.date > DayInZone(nowMs, r.tz) {
			continue
		}
		var m model.Map
		_ = json.Unmarshal([]byte(r.body), &m)
		started := false
		for _, t := range m.Tasks {
			if t.State != "pending" {
				started = true
				break
			}
		}
		if m.Refined || m.Approved || started || (m.Generation != nil && m.Generation.Error != "") {
			continue
		}
		var tried int
		if c.db.QueryRow(`SELECT 1 FROM premium_generation_jobs WHERE map_id=? AND revision=? LIMIT 1`, r.mapID, r.rev).Scan(&tried) == nil {
			continue
		}
		res, _ := c.Dispatch(map[string]any{"action": "generate", "id": r.mapID, "revision": float64(r.rev)}, delegate, true)
		return res
	}
	return nil
}

func (c *CalendarService) Dispatch(input map[string]any, delegate CalendarDelegate, automatic bool) (any, error) {
	if _, err := c.access.Require("infimium_map"); err != nil {
		return nil, err
	}
	c.Recover()
	action, _ := input["action"].(string)
	switch action {
	case "due":
		tz, _ := input["timezone"].(string)
		if _, err := ValidateTimezone(tz); err != nil {
			return nil, err
		}
		return c.Due(tz), nil
	case "dismiss_due":
		tz, _ := input["timezone"].(string)
		sig, _ := input["signature"].(string)
		if _, err := ValidateTimezone(tz); err != nil {
			return nil, err
		}
		if !sigHexRe.MatchString(sig) {
			return nil, errors.New("Invalid reminder signature.")
		}
		due := c.Due(tz)
		if due["signature"] != sig {
			return nil, errors.New("Scheduled prompts changed. Refresh the reminder.")
		}
		_, err := c.db.Exec(`INSERT INTO premium_reminders VALUES(?,?,?,?,?) ON CONFLICT(project,day,timezone) DO UPDATE SET signature=excluded.signature,dismissed_at=excluded.dismissed_at`, c.root, due["day"], tz, sig, time.Now().UnixMilli())
		if err != nil {
			return nil, err
		}
		due["dismissed"] = true
		return due, nil
	case "list":
		from, _ := input["from"].(string)
		to, _ := input["to"].(string)
		tz, _ := input["timezone"].(string)
		if !ValidateCalendarDate(from) || !ValidateCalendarDate(to) {
			return nil, errors.New("Valid calendar date required")
		}
		if _, err := ValidateTimezone(tz); err != nil {
			return nil, err
		}
		offset := intFromAny(input["offset"], 0)
		limit := intFromAny(input["limit"], 100)
		if offset < 0 || offset > 100000 || limit < 1 || limit > 200 {
			return nil, errors.New("Invalid list pagination bounds.")
		}
		archived := boolFromAny(input["archived"], false)
		all := boolFromAny(input["all"], false)
		includeBacklog := boolFromAny(input["includeBacklog"], true)
		return c.List(from, to, tz, offset, limit, archived, all, includeBacklog)
	case "job":
		id, _ := input["id"].(string)
		if _, err := uuid.Parse(id); err != nil {
			return nil, errors.New("Valid job ID required.")
		}
		return c.Job(id)
	case "create":
		task, _ := input["task"].(string)
		task = strings.TrimSpace(task)
		if len(task) < 3 || len(task) > 8000 {
			return nil, errors.New("Task must be 3-8000 characters.")
		}
		tz, _ := input["timezone"].(string)
		if _, err := ValidateTimezone(tz); err != nil {
			return nil, err
		}
		reqKey, _ := input["requestKey"].(string)
		if _, err := uuid.Parse(reqKey); err != nil {
			return nil, errors.New("Valid requestKey UUID required.")
		}
		var datePtr *string
		if d, ok := input["date"].(string); ok {
			if !ValidateCalendarDate(d) {
				return nil, errors.New("Valid calendar date required")
			}
			datePtr = &d
		}
		reqHash := util.HashJSON([]any{task, datePtr, tz})
		var prevID, prevHash string
		if err := c.db.QueryRow(`SELECT map_id,request_hash FROM premium_schedule WHERE project=? AND request_key=?`, c.root, reqKey).Scan(&prevID, &prevHash); err == nil {
			if prevHash != reqHash {
				return nil, errors.New("Request key already used for a different prompt or schedule.")
			}
			return c.Item(prevID)
		}
		if delegate == nil {
			return nil, errors.New("Calendar delegate is required to create scheduled drafts.")
		}
		m, err := delegate.CreateScheduledDraft(task, &ScheduleInput{Date: datePtr, Timezone: tz, RequestKey: reqKey, RequestHash: reqHash})
		if err != nil {
			return nil, err
		}
		return c.Item(m.ID)
	case "generate", "reschedule", "archive":
		id, _ := input["id"].(string)
		if _, err := uuid.Parse(id); err != nil {
			return nil, errors.New("Valid roadmap ID required.")
		}
		rev := intFromAny(input["revision"], 0)
		if rev < 1 {
			return nil, errors.New("Positive revision required.")
		}
		item, err := c.Item(id)
		if err != nil {
			return nil, err
		}
		if action == "generate" {
			if !c.hasPlanner {
				return nil, errors.New("No local planning model configured. The roadmap remains saved.")
			}
			if item.Archived {
				return nil, errors.New("Restore the item before generating.")
			}
			var activeID string
			if c.db.QueryRow(`SELECT id FROM premium_generation_jobs WHERE map_id=? AND state IN ('queued','running')`, id).Scan(&activeID) == nil {
				return c.Job(activeID)
			}
			if item.MapRevision != rev {
				return nil, errors.New("Roadmap changed. Refresh before generating.")
			}
			m, err := c.store.Get(id, c.root)
			if err != nil {
				return nil, err
			}
			for _, t := range m.Tasks {
				if t.State != "pending" {
					return nil, errors.New("Only unapproved, unstarted drafts can be generated.")
				}
			}
			if m.Approved {
				return nil, errors.New("Only unapproved, unstarted drafts can be generated.")
			}
			jobID := uuid.NewString()
			now := time.Now().UnixMilli()
			if _, err := c.db.Exec(`INSERT INTO premium_generation_jobs VALUES(?,?,?,?,'running',?,NULL,?,?,NULL)`, jobID, id, c.root, rev, now, os.Getpid(), now+1800000); err != nil {
				if c.db.QueryRow(`SELECT id FROM premium_generation_jobs WHERE map_id=? AND state IN ('queued','running')`, id).Scan(&activeID) == nil {
					return c.Job(activeID)
				}
				return nil, err
			}
			c.mu.Lock()
			c.ownedJobs[jobID] = true
			c.mu.Unlock()
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				defer func() {
					c.mu.Lock()
					delete(c.ownedJobs, jobID)
					closed := c.closed
					c.mu.Unlock()
					if automatic && !closed {
						c.RunDue(delegate, 0)
					}
				}()
				c.mu.Lock()
				if c.closed {
					c.mu.Unlock()
					return
				}
				c.mu.Unlock()
				genMap, err := delegate.TraceGeneration(context.Background(), id, func(ctx context.Context) (*model.Map, error) {
					return delegate.DispatchRegenerate(ctx, id, rev)
				})
				if err == nil && (genMap == nil || !genMap.Refined || (genMap.Generation != nil && genMap.Generation.Error != "")) {
					errMsg := "No validated roadmap generated."
					if genMap != nil && genMap.Generation != nil && genMap.Generation.Error != "" {
						errMsg = genMap.Generation.Error
					}
					err = errors.New(errMsg)
				}
				c.mu.Lock()
				closed := c.closed
				c.mu.Unlock()
				if closed {
					return
				}
				if err != nil {
					msg := err.Error()
					if len(msg) > 1000 {
						msg = msg[:1000]
					}
					_, _ = c.db.Exec(`UPDATE premium_generation_jobs SET state='failed',error=?,finished_at=? WHERE id=? AND state='running'`, msg, time.Now().UnixMilli(), jobID)
					return
				}
				if automatic {
					delegate.PublishScheduledDraft(genMap.ID)
				}
				_, _ = c.db.Exec(`UPDATE premium_generation_jobs SET state='completed',finished_at=? WHERE id=? AND state='running'`, time.Now().UnixMilli(), jobID)
			}()
			return c.Job(jobID)
		}

		// archive or reschedule
		if _, err := c.db.Exec(`BEGIN IMMEDIATE`); err != nil {
			return nil, err
		}
		cur, err := c.Item(id)
		if err != nil || cur.Revision != rev {
			_, _ = c.db.Exec(`ROLLBACK`)
			if err != nil {
				return nil, err
			}
			return nil, errors.New("Schedule changed. Refresh before updating.")
		}
		if action == "archive" {
			arch, ok := input["archived"].(bool)
			if !ok {
				_, _ = c.db.Exec(`ROLLBACK`)
				return nil, errors.New("archived boolean required.")
			}
			_, err = c.db.Exec(`UPDATE premium_schedule SET archived=?,revision=revision+1 WHERE map_id=? AND project=?`, boolInt(arch), id, c.root)
		} else {
			tz, _ := input["timezone"].(string)
			if _, tzErr := ValidateTimezone(tz); tzErr != nil {
				_, _ = c.db.Exec(`ROLLBACK`)
				return nil, tzErr
			}
			var dateArg any
			if d, ok := input["date"].(string); ok {
				if !ValidateCalendarDate(d) {
					_, _ = c.db.Exec(`ROLLBACK`)
					return nil, errors.New("Valid calendar date required")
				}
				dateArg = d
			}
			_, err = c.db.Exec(`UPDATE premium_schedule SET scheduled_date=?,timezone=?,revision=revision+1 WHERE map_id=? AND project=?`, dateArg, tz, id, c.root)
		}
		if err != nil {
			_, _ = c.db.Exec(`ROLLBACK`)
			return nil, err
		}
		_, err = c.db.Exec(`INSERT INTO premium_activity VALUES(?,?,?,?,?)`, fmt.Sprintf("schedule:%s:%d", id, rev+1), id, c.root, action, time.Now().UnixMilli())
		if err != nil {
			_, _ = c.db.Exec(`ROLLBACK`)
			return nil, err
		}
		if _, err := c.db.Exec(`COMMIT`); err != nil {
			_, _ = c.db.Exec(`ROLLBACK`)
			return nil, err
		}
		return c.Item(id)
	default:
		return nil, errors.New("Unsupported calendar action.")
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func intFromAny(v any, fallback int) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return fallback
	}
}

func boolFromAny(v any, fallback bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}
