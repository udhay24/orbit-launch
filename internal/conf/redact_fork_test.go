package conf

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestViewTokenOwnerCheckRequirements(t *testing.T) {
	load := func(content string) error {
		tmp, err := os.CreateTemp(t.TempDir(), "mediamtx*.yml")
		require.NoError(t, err)
		_, err = tmp.WriteString(content)
		require.NoError(t, err)
		require.NoError(t, tmp.Close())
		_, _, err = Load(tmp.Name(), nil, nil)
		return err
	}

	require.ErrorContains(t, load("viewTokenOwnerCheck: yes\n"), "authMethod")
	require.ErrorContains(t, load("viewTokenOwnerCheck: yes\nauthMethod: jwt\nauthJWTJWKS: http://x\nplayback: yes\n"), "playback")
	require.NoError(t, load("viewTokenOwnerCheck: yes\nauthMethod: jwt\nauthJWTJWKS: http://x\n"))
}
