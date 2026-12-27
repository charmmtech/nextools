package nextools

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
)

func clearDBEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"DB.HOST", "DB.PORT", "DB.USER", "DB.PASS", "DB.NAME", "APP.NAME",
		envDBMaxOpenConns, envDBMaxIdleConns, envDBConnMaxLifetime, envDBConnMaxIdleTime,
		envDBConnectTimeout, envDBSSLMode, envDBQueryMode,
	} {
		t.Setenv(key, "")
	}
}

func TestPoolConfigPrecedence(t *testing.T) {
	clearDBEnv(t)
	db := &gormDB{}
	if got := db.poolConfig(); got != DefaultPoolConfig() {
		t.Fatalf("defaults: got %+v", got)
	}

	WithPool(PoolConfig{MaxOpenConns: 20, ConnMaxLifetime: time.Hour})(db)
	want := DefaultPoolConfig()
	want.MaxOpenConns, want.ConnMaxLifetime = 20, time.Hour
	if got := db.poolConfig(); got != want {
		t.Fatalf("option: got %+v, want %+v", got, want)
	}

	t.Setenv(envDBMaxOpenConns, "3")
	t.Setenv(envDBConnMaxLifetime, "90s")
	want = PoolConfig{MaxOpenConns: 3, MaxIdleConns: 3, ConnMaxLifetime: 90 * time.Second, ConnMaxIdleTime: 5 * time.Minute}
	if got := db.poolConfig(); got != want {
		t.Fatalf("environment: got %+v, want %+v", got, want)
	}
}

func TestPoolConfigIgnoresInvalidValues(t *testing.T) {
	for _, value := range []string{"0", "-1", "many"} {
		clearDBEnv(t)
		t.Setenv(envDBMaxOpenConns, value)
		t.Setenv(envDBMaxIdleConns, value)
		t.Setenv(envDBConnMaxLifetime, value)
		t.Setenv(envDBConnMaxIdleTime, value)
		if got := (&gormDB{}).poolConfig(); got != DefaultPoolConfig() {
			t.Fatalf("%q: got %+v", value, got)
		}
	}
}

func TestPostgresDSNFromEnv(t *testing.T) {
	clearDBEnv(t)
	password := `p a'ss\w=rd`
	t.Setenv("DB.HOST", "pgbouncer")
	t.Setenv("DB.PORT", "6432")
	t.Setenv("DB.USER", "charmm")
	t.Setenv("DB.PASS", password)
	t.Setenv("DB.NAME", "wallet_main")
	t.Setenv("APP.NAME", "wallet")

	cfg, err := pgx.ParseConfig((&gormDB{}).postgresDSNFromEnv())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "pgbouncer" || cfg.Port != 6432 || cfg.User != "charmm" || cfg.Password != password || cfg.Database != "wallet_main" {
		t.Fatalf("unexpected target %s:%d user %s database %s", cfg.Host, cfg.Port, cfg.User, cfg.Database)
	}
	if cfg.DefaultQueryExecMode != pgx.QueryExecModeCacheDescribe {
		t.Fatalf("query mode: got %s", cfg.DefaultQueryExecMode)
	}
	if cfg.ConnectTimeout != defaultConnectTimeout {
		t.Fatalf("connect timeout: got %s", cfg.ConnectTimeout)
	}
	// PgBouncer refuses startup parameters it doesn't know.
	if len(cfg.RuntimeParams) != 1 || cfg.RuntimeParams["application_name"] != "wallet" {
		t.Fatalf("startup parameters: got %v", cfg.RuntimeParams)
	}
}

func TestConnectAppliesThePool(t *testing.T) {
	clearDBEnv(t)
	t.Setenv(envDBMaxOpenConns, "7")
	db := NewDatabase(&gorm.Config{}, WithSqlitePath(filepath.Join(t.TempDir(), "pool.db")))
	db.Connect()
	sqlDB, err := db.GetEngine().(*gorm.DB).DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if got := sqlDB.Stats().MaxOpenConnections; got != 7 {
		t.Fatalf("max open connections: got %d, want 7", got)
	}
}
