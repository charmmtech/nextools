package nextools

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Environment variables that tune how a service connects to Postgres. They are read once, in
// Connect. Put a value in the shared db secret to change every service, or in one service's own
// db secret to change only that one.
const (
	envDBMaxOpenConns    = "DB.MAX_OPEN_CONNS"
	envDBMaxIdleConns    = "DB.MAX_IDLE_CONNS"
	envDBConnMaxLifetime = "DB.CONN_MAX_LIFETIME"
	envDBConnMaxIdleTime = "DB.CONN_MAX_IDLE_TIME"
	envDBConnectTimeout  = "DB.CONNECT_TIMEOUT"
	envDBSSLMode         = "DB.SSLMODE"
	envDBQueryMode       = "DB.QUERY_MODE"
)

const (
	defaultConnectTimeout = 10 * time.Second

	// defaultQueryMode makes pgx send unnamed statements, which work the same through PgBouncer
	// and straight to Postgres. pgx's own default keeps named statements on the server, and
	// PgBouncer shares those between clients. After a migration adds a column, even a freshly
	// started service then gets "cached plan must not change result type" from SELECT *.
	defaultQueryMode = "cache_describe"
)

// PoolConfig limits the connections one service instance keeps to its database.
// Zero fields keep the defaults of DefaultPoolConfig.
type PoolConfig struct {
	// MaxOpenConns is the most connections open at once. Queries beyond it wait for a free one.
	MaxOpenConns int
	// MaxIdleConns is how many unused connections stay open for the next query.
	MaxIdleConns int
	// ConnMaxLifetime closes a connection this long after it was opened.
	ConnMaxLifetime time.Duration
	// ConnMaxIdleTime closes a connection that has not been used for this long.
	ConnMaxIdleTime time.Duration
}

// DefaultPoolConfig returns the limits every service starts from. They are small because all
// services share one Postgres server.
func DefaultPoolConfig() PoolConfig {
	return PoolConfig{
		MaxOpenConns:    10,
		MaxIdleConns:    4,
		ConnMaxLifetime: 30 * time.Minute,
		ConnMaxIdleTime: 5 * time.Minute,
	}
}

// WithPool changes the pool limits of one service. The DB.* pool variables still win over it, so
// a limit can be changed in production without a release.
func WithPool(pool PoolConfig) DatabaseOption {
	return func(db *gormDB) {
		db.pool = pool
	}
}

// poolConfig resolves the pool limits: environment first, then WithPool, then the defaults.
func (db *gormDB) poolConfig() PoolConfig {
	pool := DefaultPoolConfig()
	if db.pool.MaxOpenConns > 0 {
		pool.MaxOpenConns = db.pool.MaxOpenConns
	}
	if db.pool.MaxIdleConns > 0 {
		pool.MaxIdleConns = db.pool.MaxIdleConns
	}
	if db.pool.ConnMaxLifetime > 0 {
		pool.ConnMaxLifetime = db.pool.ConnMaxLifetime
	}
	if db.pool.ConnMaxIdleTime > 0 {
		pool.ConnMaxIdleTime = db.pool.ConnMaxIdleTime
	}

	pool.MaxOpenConns = db.envCount(envDBMaxOpenConns, pool.MaxOpenConns)
	pool.MaxIdleConns = min(db.envCount(envDBMaxIdleConns, pool.MaxIdleConns), pool.MaxOpenConns)
	pool.ConnMaxLifetime = db.envDuration(envDBConnMaxLifetime, pool.ConnMaxLifetime)
	pool.ConnMaxIdleTime = db.envDuration(envDBConnMaxIdleTime, pool.ConnMaxIdleTime)
	return pool
}

// applyPool sets the pool limits on an open database.
func (db *gormDB) applyPool(sqlDB *sql.DB) {
	pool := db.poolConfig()
	sqlDB.SetMaxOpenConns(pool.MaxOpenConns)
	sqlDB.SetMaxIdleConns(pool.MaxIdleConns)
	if db.dbType == "sqlite" {
		return // an in-memory SQLite database is gone once its connection closes
	}
	sqlDB.SetConnMaxLifetime(pool.ConnMaxLifetime)
	sqlDB.SetConnMaxIdleTime(pool.ConnMaxIdleTime)
	db.logf(LevelInfo, "🏊 Connection pool: %d open, %d idle, lifetime %s, idle time %s",
		pool.MaxOpenConns, pool.MaxIdleConns, pool.ConnMaxLifetime, pool.ConnMaxIdleTime)
}

// postgresDSNFromEnv builds the connection string from the DB.* environment variables.
func (db *gormDB) postgresDSNFromEnv() string {
	queryMode := strings.TrimSpace(os.Getenv(envDBQueryMode))
	if queryMode == "" {
		queryMode = defaultQueryMode
	}
	// Postgres takes whole seconds, and 0 would mean no limit.
	timeout := max(int(db.envDuration(envDBConnectTimeout, defaultConnectTimeout)/time.Second), 1)

	settings := []struct{ key, value string }{
		{"host", os.Getenv("DB.HOST")},
		{"port", os.Getenv("DB.PORT")},
		{"user", os.Getenv("DB.USER")},
		{"password", os.Getenv("DB.PASS")},
		{"dbname", os.Getenv("DB.NAME")},
		{"sslmode", os.Getenv(envDBSSLMode)},
		{"connect_timeout", strconv.Itoa(timeout)},
		// Names the service in pg_stat_activity and in PgBouncer's SHOW CLIENTS.
		{"application_name", os.Getenv("APP.NAME")},
		{"default_query_exec_mode", queryMode},
	}

	escape := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	parts := make([]string, 0, len(settings))
	for _, setting := range settings {
		if setting.value != "" {
			parts = append(parts, fmt.Sprintf("%s='%s'", setting.key, escape.Replace(setting.value)))
		}
	}
	return strings.Join(parts, " ")
}

// envCount reads a whole number of at least 1. Anything else is logged and ignored: database/sql
// reads 0 as "no limit", which is what these settings are here to prevent.
func (db *gormDB) envCount(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		db.logf(LevelWarn, "[🧨] %s must be a whole number above 0, using %d [🧨]", key, fallback)
		return fallback
	}
	return value
}

// envDuration reads a duration such as "30m" or "90s". Anything else is logged and ignored.
func (db *gormDB) envDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		db.logf(LevelWarn, "[🧨] %s must be a duration such as 30m, using %s [🧨]", key, fallback)
		return fallback
	}
	return value
}
