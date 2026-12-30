package main

import (
	"context"
	"fmt"
	"time"

	"github.com/fraser-isbester/tusk/internal/client"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/connect"
	"github.com/fraser-isbester/tusk/internal/rules"
)

// productionRulesTestDeps wires `rules test` to a real database. The *client.DB is
// returned as a rules.Source, so the command itself (rules_test_cmd.go) only
// ever sees the three read methods.
func productionRulesTestDeps() rulesTestDeps {
	return rulesTestDeps{
		open: openSource,
		wait: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		now: time.Now,
	}
}

func openSource(ctx context.Context, p config.Profile, dsn string) (rules.Source, func(), error) {
	if dsn != "" {
		p = config.Profile{URL: dsn}
	}
	target, closeTunnel, err := connect.Open(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	database, err := client.New(target.DSN, target.Options()...)
	if err != nil {
		_ = closeTunnel()
		return nil, nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := database.Pool().Ping(pingCtx); err != nil {
		database.Close()
		_ = closeTunnel()
		return nil, nil, fmt.Errorf("could not connect: %w", err)
	}
	return database, func() {
		database.Close()
		_ = closeTunnel()
	}, nil
}
