package kobo

import (
	"testing"
)

func TestPostgresURLEncodesCredentials(t *testing.T) {
	got := PostgresURL("pg.internal", 5432, "koboform", "kobo user", "p@ss/w:rd%#?")
	want := "postgis://kobo%20user:p%40ss%2Fw%3Ard%25%23%3F@pg.internal:5432/koboform"
	if got != want {
		t.Fatalf("PostgresURL() = %q, want %q", got, want)
	}
}

func TestPostgresURLBracketsIPv6(t *testing.T) {
	got := PostgresURL("fd00::5", 5433, "kobocat", "u", "p")
	want := "postgis://u:p@[fd00::5]:5433/kobocat"
	if got != want {
		t.Fatalf("PostgresURL() = %q, want %q", got, want)
	}
}

func TestNormalizePostgresURL(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"postgres://u:p@h:5432/db", "postgis://u:p@h:5432/db"},
		{"postgresql://u:p@h/db?sslmode=require", "postgis://u:p@h/db?sslmode=require"},
		{"postgis://u:p@h/db", "postgis://u:p@h/db"},
	}
	for _, c := range cases {
		got, err := NormalizePostgresURL(c.in)
		if err != nil {
			t.Fatalf("NormalizePostgresURL(%q) error: %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("NormalizePostgresURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizePostgresURLRejectsOtherSchemes(t *testing.T) {
	for _, in := range []string{"mysql://u:p@h/db", "h:5432/db", ""} {
		if _, err := NormalizePostgresURL(in); err == nil {
			t.Errorf("NormalizePostgresURL(%q) accepted, want error", in)
		}
	}
}

func TestRedisDBNumbersArePinned(t *testing.T) {
	want := map[string]int{"enketo": 0, "session": 1, "broker": 2, "cache": 4}
	got := map[string]int{
		"enketo":  RedisDBEnketo,
		"session": RedisDBSession,
		"broker":  RedisDBBroker,
		"cache":   RedisDBCache,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("redis db %s = %d, want %d: changing it strands existing sessions, queues and cache", k, got[k], v)
		}
	}
}

func TestRedisURLAppendsDBAndKeepsQuery(t *testing.T) {
	cases := []struct {
		base string
		db   int
		want string
	}{
		{"redis://:secret@redis:6379", 2, "redis://:secret@redis:6379/2"},
		{"redis://:secret@redis:6379/", 4, "redis://:secret@redis:6379/4"},
		{"rediss://default:s%40t@cache.example:6380?ssl_cert_reqs=CERT_REQUIRED", 1, "rediss://default:s%40t@cache.example:6380/1?ssl_cert_reqs=CERT_REQUIRED"},
	}
	for _, c := range cases {
		got, err := RedisURL(c.base, c.db)
		if err != nil {
			t.Fatalf("RedisURL(%q) error: %v", c.base, err)
		}
		if got != c.want {
			t.Errorf("RedisURL(%q, %d) = %q, want %q", c.base, c.db, got, c.want)
		}
	}
}

func TestRedisURLRejectsDBInBase(t *testing.T) {
	if _, err := RedisURL("redis://redis:6379/3", 2); err == nil {
		t.Fatal("RedisURL accepted a base URL that already names a database")
	}
}

func TestRedisURLRejectsOtherSchemes(t *testing.T) {
	for _, in := range []string{"http://redis:6379", "redis:6379", ""} {
		if _, err := RedisURL(in, 0); err == nil {
			t.Errorf("RedisURL(%q) accepted, want error", in)
		}
	}
}

func TestMongoURLValidated(t *testing.T) {
	for _, ok := range []string{"mongodb://u:p@m:27017/formhub", "mongodb+srv://u:p@cluster.example/formhub"} {
		if err := ValidateMongoURL(ok); err != nil {
			t.Errorf("ValidateMongoURL(%q) error: %v", ok, err)
		}
	}
	for _, bad := range []string{"postgres://h/db", ""} {
		if err := ValidateMongoURL(bad); err == nil {
			t.Errorf("ValidateMongoURL(%q) accepted, want error", bad)
		}
	}
}
