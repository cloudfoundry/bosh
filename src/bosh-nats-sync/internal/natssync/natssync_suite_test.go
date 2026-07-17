package natssync

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestNatsSync(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "NatsSync Suite")
}
