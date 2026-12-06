package config

import (
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5/pgconn"
)

// Endpoint describes where the profile connects, for showing to a person:
// "host:port/database", or "via kube-port-forward svc/postgres /database" for
// a tunnel. It is built from parsed fields and never from the raw connection
// string, so no user name, password or query parameter can leak into it.
func (p Profile) Endpoint() string {
	host, port, database := p.endpointParts()
	if p.Connect != nil && p.Connect.Via != "" && p.Connect.Via != "direct" {
		via := p.Connect.Via
		switch {
		case p.Connect.Target != "":
			via += " " + p.Connect.Target
		case len(p.Connect.Command) > 0:
			via += " " + p.Connect.Command[0]
		}
		return fmt.Sprintf("via %s /%s", via, database)
	}
	if len(host) > 0 && host[0] == '/' {
		return fmt.Sprintf("%s/%s", host, database) // unix socket directory
	}
	return fmt.Sprintf("%s:%d/%s", host, port, database)
}

func (p Profile) endpointParts() (host string, port int, database string) {
	if p.URL != "" {
		if cfg, err := pgconn.ParseConfig(p.URL); err == nil {
			return cfg.Host, int(cfg.Port), cfg.Database
		}
		return "(invalid url)", 0, ""
	}
	host, port, database = p.Host, p.Port, p.Database
	if host == "" {
		host = "localhost"
	}
	if port == 0 {
		port = 5432
	}
	if database == "" {
		database = "postgres"
	}
	return host, port, database
}

// ProfileNames returns the configured profile names, sorted.
func (c *Config) ProfileNames() []string {
	if c == nil {
		return nil
	}
	names := make([]string, 0, len(c.Profiles))
	for name := range c.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
