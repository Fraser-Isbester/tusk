package view

import (
	"github.com/fraser-isbester/tusk/internal/client/clienttest"
	"github.com/fraser-isbester/tusk/internal/config"
	"github.com/fraser-isbester/tusk/internal/session"
)

// testSession is a session over an empty fake source, never started.
func testSession(name, color string) *session.Session {
	return session.New(session.Parts{
		Name:     name,
		Profile:  config.Profile{Color: color},
		ConnUser: "tester",
		Source:   &clienttest.Fake{},
	})
}

// testSessionWith is testSession with the parts adjusted.
func testSessionWith(adjust func(*session.Parts)) *session.Session {
	p := session.Parts{Name: "test", ConnUser: "tester", Source: &clienttest.Fake{}}
	adjust(&p)
	return session.New(p)
}
