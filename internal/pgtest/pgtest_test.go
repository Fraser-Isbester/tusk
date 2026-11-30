package pgtest

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestWithDatabaseOverridesQueryParams(t *testing.T) {
	for _, dsn := range []string{
		"postgres://u:p@localhost:5432/dev?sslmode=disable",
		"postgres://u:p@localhost:5432/postgres?dbname=dev&sslmode=disable",
		"postgresql://u:p@localhost/?database=dev",
		"postgres://u:p@localhost/?db%6Eame=dev",                     // pgx percent-decodes keys
		"postgres://u@localhost/dev?application_name=a#b&dbname=dev", // '#' is data to pgx
		"postgres://u:p?w@localhost/dev?dbname=dev",                  // '?' in userinfo
		"postgres://u@localhost/dev?",
	} {
		got, err := WithDatabase(dsn, "tusk_test_x")
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		cfg, err := pgx.ParseConfig(got)
		if err != nil {
			t.Fatalf("%s -> %s: %v", dsn, got, err)
		}
		if cfg.Database != "tusk_test_x" {
			t.Errorf("%s -> %s: database %q, want tusk_test_x", dsn, got, cfg.Database)
		}
	}
}

// pgx (>= 5.11) reads '+' in URI query values literally, so retained
// parameters must pass through byte-for-byte rather than via url.Values,
// which would turn %20 into '+'.
func TestWithDatabasePreservesQueryValues(t *testing.T) {
	for _, dsn := range []string{
		"postgres://u@localhost/dev?password=two%20words&sslmode=disable",
		"postgres://u@localhost/dev?password=a+b",
		"postgres://u@localhost/dev?password=a%2Bb&dbname=dev",
		"postgres://u@localhost/dev?application_name=a%26b%20c",
		"postgres://u@localhost/dev?application_name=a#b%20c",
	} {
		want, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		got, err := WithDatabase(dsn, "tusk_test_x")
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		cfg, err := pgx.ParseConfig(got)
		if err != nil {
			t.Fatalf("%s -> %s: %v", dsn, got, err)
		}
		if cfg.Password != want.Password {
			t.Errorf("%s -> %s: password %q, want %q", dsn, got, cfg.Password, want.Password)
		}
		if a, b := cfg.RuntimeParams["application_name"], want.RuntimeParams["application_name"]; a != b {
			t.Errorf("%s -> %s: application_name %q, want %q", dsn, got, a, b)
		}
	}
}

func TestCreateDatabaseRejectsKeywordDSNBeforeConnecting(t *testing.T) {
	// Port 1 is never listening: reaching the connect step would surface a dial
	// error instead of the validation error.
	_, err := CreateDatabase(context.Background(), "host=127.0.0.1 port=1 user=postgres dbname=postgres")
	if err == nil || !strings.Contains(err.Error(), "must be a postgres:// URL") {
		t.Fatalf("got %v, want DSN validation error", err)
	}
}
