package kobo

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
)

// Redis database numbers. KPI reads Enketo's database, so Enketo and KPI must agree on 0.
const (
	RedisDBEnketo  = 0
	RedisDBSession = 1
	RedisDBBroker  = 2
	RedisDBCache   = 4
)

const postgisScheme = "postgis"

// PostgresURL uses postgis:// for both databases: KoboCAT requires it, and the Helm chart's
// mix of postgres:// and postgis:// was a source of broken installs.
func PostgresURL(host string, port int32, database, user, password string) string {
	u := url.URL{
		Scheme: postgisScheme,
		User:   url.UserPassword(user, password),
		Host:   net.JoinHostPort(host, strconv.Itoa(int(port))),
		Path:   "/" + database,
	}
	return u.String()
}

func NormalizePostgresURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("postgres URL: %w", err)
	}
	switch u.Scheme {
	case "postgres", "postgresql", postgisScheme:
	default:
		return "", fmt.Errorf("postgres URL must use postgres://, postgresql:// or postgis://, got %q", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("postgres URL has no host")
	}
	u.Scheme = postgisScheme
	return u.String(), nil
}

func RedisURL(base string, db int) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("redis URL: %w", err)
	}
	if u.Scheme != "redis" && u.Scheme != "rediss" {
		return "", fmt.Errorf("redis URL must use redis:// or rediss://, got %q", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("redis URL has no host")
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("redis URL must not name a database (%s): the operator assigns the numbers", u.Path)
	}
	u.Path = "/" + strconv.Itoa(db)
	u.RawPath = ""
	return u.String(), nil
}

func ValidateMongoURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("mongo URL: %w", err)
	}
	if u.Scheme != "mongodb" && u.Scheme != "mongodb+srv" {
		return fmt.Errorf("mongo URL must use mongodb:// or mongodb+srv://, got %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("mongo URL has no host")
	}
	return nil
}
