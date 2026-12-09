package db

import (
	"database/sql"
	"log/slog"
	"os"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"

	_ "github.com/lib/pq"
)

// New opens the pool of connections to the database and checks it answers.
// The pool is bounded: without a limit, a burst of requests opens as many
// connections as it likes and Postgres refuses the ones past max_connections.
func New(dbConfig utils.DBConfig) *sql.DB {
	conn, err := sql.Open(dbConfig.Driver, dbConfig.Dsn)
	if err != nil {
		slog.Error("cannot connect to the database", "error", err)
		os.Exit(1)
	}
	conn.SetMaxOpenConns(dbConfig.MaxOpenConns)
	conn.SetMaxIdleConns(dbConfig.MaxIdleConns)
	conn.SetConnMaxLifetime(dbConfig.ConnMaxLifetime)
	conn.SetConnMaxIdleTime(dbConfig.ConnMaxIdleTime)
	if err = conn.Ping(); err != nil {
		slog.Error("cannot reach the database", "error", err)
		os.Exit(1)
	}

	return conn
}
