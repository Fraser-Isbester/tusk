package main

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestTusk(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Tusk CLI Suite")
}
