package admin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func FuzzHostOfWebsite(f *testing.F) {
	for _, prefix := range []string{"", "localhost.", "127.0.0.1.", "[::1].", "kapi.local.", "a:b."} {
		f.Add(prefix)
	}
	f.Fuzz(func(t *testing.T, prefix string) {
		for _, suffix := range []string{"", ".", ":9090", ".:80"} {
			require.False(t, isPrivateHost(hostname(prefix+"evil.example"+suffix)))
		}
	})
}
