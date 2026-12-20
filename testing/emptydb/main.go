// Command emptydb writes an empty Hermes-shaped state.db (the tables history
// and usage read, with no rows) so a hermetic test instance's /api/history and
// /api/usage endpoints answer empty instead of 503. Never touches the real
// ~/.hermes/state.db.
package main

import (
	"database/sql"
	"log"
	"os"

	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: emptydb <path>")
	}
	path := os.Args[1]
	os.Remove(path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	stmts := []string{
		`CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			source TEXT NOT NULL DEFAULT '',
			created_source TEXT,
			title TEXT,
			cwd TEXT,
			started_at REAL NOT NULL DEFAULT 0,
			last_activity_at REAL,
			message_count INTEGER NOT NULL DEFAULT 0,
			hidden INTEGER NOT NULL DEFAULT 0,
			model TEXT,
			parent_session_id TEXT,
			system_prompt TEXT
		)`,
		`CREATE TABLE messages (
			id INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT,
			tool_name TEXT,
			tool_calls TEXT,
			timestamp REAL NOT NULL DEFAULT 0,
			active INTEGER NOT NULL DEFAULT 1
		)`,
		`CREATE VIEW messages_fts_src AS SELECT id, content, tool_name, tool_calls FROM messages`,
		`CREATE VIRTUAL TABLE messages_fts USING fts5(content, tool_name, tool_calls, content='messages_fts_src', content_rowid='id')`,
		`CREATE TABLE session_model_usage (
			session_id TEXT NOT NULL,
			model TEXT NOT NULL,
			billing_provider TEXT NOT NULL DEFAULT '',
			billing_base_url TEXT NOT NULL DEFAULT '',
			billing_mode TEXT NOT NULL DEFAULT '',
			task TEXT NOT NULL DEFAULT '',
			api_call_count INTEGER NOT NULL DEFAULT 0,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0,
			cache_write_tokens INTEGER NOT NULL DEFAULT 0,
			reasoning_tokens INTEGER NOT NULL DEFAULT 0,
			estimated_cost_usd REAL NOT NULL DEFAULT 0,
			actual_cost_usd REAL NOT NULL DEFAULT 0,
			cost_status TEXT,
			cost_source TEXT,
			first_seen REAL,
			last_seen REAL
		)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			log.Fatalf("%s: %v", s, err)
		}
	}
	log.Printf("emptydb: wrote %s", path)
}
