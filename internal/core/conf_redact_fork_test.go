package core

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/conf"
)

func TestRedactRedisPasswords(t *testing.T) {
	c, _, err := conf.Load("", nil, nil)
	require.NoError(t, err)

	c.StreamRegistryPassword = "registry-secret"
	c.BackendRedisPassword = "backend-secret"

	redacted := redactConfig(c)
	require.Equal(t, conf.RedactedCredential, redacted.StreamRegistryPassword)
	require.Equal(t, conf.RedactedCredential, redacted.BackendRedisPassword)
	require.Equal(t, "registry-secret", c.StreamRegistryPassword)

	// sending back the output of /config/global/get must not overwrite the real passwords.
	var optional conf.OptionalGlobal
	require.NoError(t, optional.UnmarshalJSON(
		[]byte(`{"streamRegistryPassword":"<redacted>","backendRedisPassword":"<redacted>"}`)))
	require.NoError(t, restoreRedactedGlobalValues(optional.Values, c))
	require.NoError(t, c.PatchGlobal(&optional))
	require.Equal(t, "registry-secret", c.StreamRegistryPassword)
	require.Equal(t, "backend-secret", c.BackendRedisPassword)
}
