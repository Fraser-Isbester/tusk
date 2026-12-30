package client_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fraser-isbester/tusk/internal/client"
)

var _ = Describe("ParseSQLComment", func() {
	It("extracts all known keys from a trailing block comment", func() {
		query := `SELECT * FROM users /* app='myapp',route='/users',controller='UsersController',action='index',framework='rails' */`
		c := client.ParseSQLComment(query)
		Expect(c.App).To(Equal("myapp"))
		Expect(c.Route).To(Equal("/users"))
		Expect(c.Controller).To(Equal("UsersController"))
		Expect(c.Action).To(Equal("index"))
		Expect(c.Framework).To(Equal("rails"))
	})

	It("returns an empty comment when there is no block comment", func() {
		c := client.ParseSQLComment("SELECT 1")
		Expect(c).To(Equal(client.SQLComment{}))
	})

	It("returns an empty comment for an empty string", func() {
		c := client.ParseSQLComment("")
		Expect(c).To(Equal(client.SQLComment{}))
	})

	It("handles a subset of keys", func() {
		query := `SELECT 1 /* app='svc',route='/health' */`
		c := client.ParseSQLComment(query)
		Expect(c.App).To(Equal("svc"))
		Expect(c.Route).To(Equal("/health"))
		Expect(c.Controller).To(BeEmpty())
		Expect(c.Action).To(BeEmpty())
		Expect(c.Framework).To(BeEmpty())
	})

	It("ignores unknown keys", func() {
		query := `SELECT 1 /* unknown='val',app='x' */`
		c := client.ParseSQLComment(query)
		Expect(c.App).To(Equal("x"))
	})

	It("handles empty values", func() {
		query := `SELECT 1 /* app='',route='' */`
		c := client.ParseSQLComment(query)
		Expect(c.App).To(BeEmpty())
		Expect(c.Route).To(BeEmpty())
	})

	It("only matches a trailing block comment", func() {
		query := `SELECT /* app='inner' */ 1 FROM t`
		c := client.ParseSQLComment(query)
		// The regex requires the comment at the end of the string
		Expect(c).To(Equal(client.SQLComment{}))
	})
})
