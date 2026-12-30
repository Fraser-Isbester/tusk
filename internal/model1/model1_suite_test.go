package model1

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestModel1(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Model1 Suite")
}
