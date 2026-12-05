package tui

import (
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/db/dbtest"
	"github.com/fraser-isbester/tusk/internal/session"
)

// testSession is a session over an empty fake source, never started.
func testSession(name, color, user string, readonly bool) *session.Session {
	return session.New(session.Parts{
		Name:     name,
		Profile:  config.Profile{Color: color, Readonly: readonly},
		ConnUser: user,
		Source:   &dbtest.Fake{},
	})
}

// testSessionWith is testSession with the parts adjusted.
func testSessionWith(name string, adjust func(*session.Parts)) *session.Session {
	p := session.Parts{Name: name, ConnUser: "tester", Source: &dbtest.Fake{}}
	adjust(&p)
	return session.New(p)
}
