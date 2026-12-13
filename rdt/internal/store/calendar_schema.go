package store

import "database/sql"

func MigrateCalendar(db *sql.DB) error {
	if _, err := db.Exec(`PRAGMA foreign_keys=ON; BEGIN IMMEDIATE;`); err != nil {
		return err
	}
	ddl := `
		CREATE UNIQUE INDEX IF NOT EXISTS maps_identity ON maps(id,project);
		CREATE TABLE IF NOT EXISTS premium_reminders(
			project TEXT NOT NULL, day TEXT NOT NULL, timezone TEXT NOT NULL,
			signature TEXT NOT NULL, dismissed_at INTEGER NOT NULL,
			PRIMARY KEY(project,day,timezone)
		);
		CREATE TABLE IF NOT EXISTS premium_schedule(
			map_id TEXT PRIMARY KEY, project TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 1,
			scheduled_date TEXT, timezone TEXT NOT NULL DEFAULT 'UTC', archived INTEGER NOT NULL DEFAULT 0,
			request_key TEXT, request_hash TEXT,
			FOREIGN KEY(map_id,project) REFERENCES maps(id,project) ON DELETE CASCADE,
			UNIQUE(project,request_key)
		);
		CREATE INDEX IF NOT EXISTS schedule_project_date ON premium_schedule(project,scheduled_date);
		CREATE TABLE IF NOT EXISTS premium_activity(
			event_key TEXT PRIMARY KEY, map_id TEXT NOT NULL, project TEXT NOT NULL,
			kind TEXT NOT NULL, occurred_at INTEGER NOT NULL,
			FOREIGN KEY(map_id,project) REFERENCES maps(id,project) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS activity_project_time ON premium_activity(project,occurred_at);
		CREATE TABLE IF NOT EXISTS premium_generation_jobs(
			id TEXT PRIMARY KEY, map_id TEXT NOT NULL, project TEXT NOT NULL,
			revision INTEGER NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL,
			finished_at INTEGER, owner_pid INTEGER NOT NULL, expires_at INTEGER NOT NULL, error TEXT,
			FOREIGN KEY(map_id,project) REFERENCES maps(id,project) ON DELETE CASCADE
		);
		CREATE UNIQUE INDEX IF NOT EXISTS active_generation ON premium_generation_jobs(map_id)
			WHERE state IN ('queued','running');
		CREATE TABLE IF NOT EXISTS premium_generation_progress(
			map_id TEXT NOT NULL,revision INTEGER NOT NULL,phase TEXT NOT NULL,updated_at INTEGER NOT NULL,
			PRIMARY KEY(map_id,revision),FOREIGN KEY(map_id) REFERENCES maps(id) ON DELETE CASCADE
		);
		CREATE TRIGGER IF NOT EXISTS calendar_generation_failed AFTER UPDATE OF state ON premium_generation_jobs
			WHEN NEW.state IN ('failed','interrupted') AND OLD.state != NEW.state BEGIN
			INSERT OR IGNORE INTO premium_activity(event_key,map_id,project,kind,occurred_at)
			VALUES('job:'||NEW.id||':'||NEW.state,NEW.map_id,NEW.project,'generation-'||NEW.state,NEW.finished_at);
		END;
		CREATE TRIGGER IF NOT EXISTS calendar_map_created AFTER INSERT ON maps BEGIN
			INSERT OR IGNORE INTO premium_schedule(map_id,project) VALUES(NEW.id,NEW.project);
		END;
		CREATE TRIGGER IF NOT EXISTS calendar_map_event AFTER INSERT ON map_events
			WHEN NEW.action IN ('created','refine','regenerate','generation-error','handoff','complete','verify','review_check') BEGIN
			INSERT OR IGNORE INTO premium_activity(event_key,map_id,project,kind,occurred_at)
			SELECT NEW.map_id||':'||NEW.revision||':'||NEW.action,NEW.map_id,project,NEW.action,NEW.created_at
			FROM maps WHERE id=NEW.map_id;
		END;
		INSERT OR IGNORE INTO premium_schedule(map_id,project) SELECT id,project FROM maps;
		INSERT OR IGNORE INTO premium_activity(event_key,map_id,project,kind,occurred_at)
			SELECT e.map_id||':'||e.revision||':'||e.action,e.map_id,m.project,e.action,e.created_at
			FROM map_events e JOIN maps m ON m.id=e.map_id
			WHERE e.action IN ('created','refine','regenerate','generation-error','handoff','complete','verify','review_check');
	`
	if _, err := db.Exec(ddl); err != nil {
		_, _ = db.Exec(`ROLLBACK`)
		return err
	}
	if _, err := db.Exec(`COMMIT`); err != nil {
		_, _ = db.Exec(`ROLLBACK`)
		return err
	}
	return nil
}
