package cameraaccess

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/mediamtx/internal/test"
)

func newAccess(t *testing.T, addr string, password string) *Access {
	a := &Access{
		RedisAddress:  addr,
		RedisPassword: password,
		BlockKey:      "camera:blocked_stream_ids",
		OwnerKey:      "camera:stream_ids",
		PathPrefix:    "live/",
		Parent:        test.NilLogger,
	}
	a.Initialize()
	t.Cleanup(a.Close)
	return a
}

func TestCheck(t *testing.T) {
	s := miniredis.RunT(t)
	_, err := s.SAdd("camera:blocked_stream_ids", "BAD1", "NOPREFIX")
	require.NoError(t, err)

	a := newAccess(t, s.Addr(), "")

	for _, ca := range []struct {
		name    string
		path    string
		wantErr string
	}{
		{"blocked", "live/BAD1", "stream 'BAD1' is blocked"},
		{"not blocked", "live/CAM1", ""},
		{"unregistered camera", "live/ANYTHING", ""},
		{"blocked without prefix", "NOPREFIX", "stream 'NOPREFIX' is blocked"},
		{"other prefix", "other/BAD1", ""},
	} {
		t.Run(ca.name, func(t *testing.T) {
			err := a.Check(ca.path)
			if ca.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, ca.wantErr)
			}
		})
	}
}

func TestCheckFailurePolicy(t *testing.T) {
	t.Run("missing set", func(t *testing.T) {
		s := miniredis.RunT(t)
		require.NoError(t, newAccess(t, s.Addr(), "").Check("live/CAM1"))
	})

	// without a copy every camera is refused: letting them in lets in every blocked camera.
	t.Run("redis down without a copy", func(t *testing.T) {
		s := miniredis.RunT(t)
		addr := s.Addr()
		s.Close()
		require.EqualError(t, newAccess(t, addr, "").Check("live/CAM1"),
			"blocklist unavailable, refusing stream 'CAM1'")
	})

	t.Run("wrong password without a copy", func(t *testing.T) {
		s := miniredis.RunT(t)
		s.RequireAuth("secret")
		_, err := s.SAdd("camera:blocked_stream_ids", "BAD1")
		require.NoError(t, err)
		require.Error(t, newAccess(t, s.Addr(), "wrong").Check("live/CAM1"))
	})

	t.Run("password", func(t *testing.T) {
		s := miniredis.RunT(t)
		s.RequireAuth("secret")
		_, err := s.SAdd("camera:blocked_stream_ids", "BAD1")
		require.NoError(t, err)
		require.Error(t, newAccess(t, s.Addr(), "secret").Check("live/BAD1"))
	})
}

func TestCheckViewToken(t *testing.T) {
	s := miniredis.RunT(t)
	_, err := s.SAdd("camera:stream_ids:owned:one", "CAM1")
	require.NoError(t, err)
	_, err = s.SAdd("camera:stream_ids:owned:two", "CAM2")
	require.NoError(t, err)

	a := newAccess(t, s.Addr(), "")
	a.ExemptKeys = []string{"orchestrator"}

	require.NoError(t, a.CheckViewToken("one", "live/CAM1"))
	require.NoError(t, a.CheckViewToken("orchestrator", "live/CAM2"))
	require.EqualError(t, a.CheckViewToken("one", "live/CAM2"), "key 'one' does not own stream 'CAM2'")
	require.EqualError(t, a.CheckViewToken("unknown", "live/CAM1"), "key 'unknown' does not own stream 'CAM1'")
	require.Error(t, a.CheckViewToken("one", "other/CAM1"))

	// a Redis outage: pairs seen before keep working, nothing new does.
	s.Close()
	require.NoError(t, a.CheckViewToken("one", "live/CAM1"))
	require.ErrorContains(t, a.CheckViewToken("one", "live/CAM2"), "unavailable")
	require.ErrorContains(t, a.CheckViewToken("two", "live/CAM1"), "unavailable")
}

const (
	blockKey   = "camera:blocked_stream_ids"
	versionKey = "camera:blocked_stream_ids:version"
)

func setBlocklist(t *testing.T, s *miniredis.Miniredis, version string, ids ...string) {
	s.Del(blockKey)
	if len(ids) != 0 {
		_, err := s.SAdd(blockKey, ids...)
		require.NoError(t, err)
	}
	require.NoError(t, s.Set(versionKey, version))
}

// newCopyAccess syncs by hand: the background sync is off, so tests decide when it runs.
func newCopyAccess(t *testing.T, addr string, file string) *Access {
	a := newAccess(t, addr, "")
	a.BlocklistFile = file
	a.loadFile()
	return a
}

func copyVersion(a *Access) string {
	if l := a.blocked.Load(); l != nil {
		return l.version
	}
	return ""
}

func TestBlocklistCopy(t *testing.T) {
	t.Run("answers when redis is down", func(t *testing.T) {
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1", "BAD1")
		a := newCopyAccess(t, s.Addr(), "")
		a.sync()

		s.Close()

		require.EqualError(t, a.Check("live/BAD1"), "stream 'BAD1' is blocked")
		require.NoError(t, a.Check("live/CAM1"))
	})

	t.Run("downloads only when the version changes", func(t *testing.T) {
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1", "BAD1")
		a := newCopyAccess(t, s.Addr(), "")
		a.sync()

		_, err := s.SAdd(blockKey, "BAD2")
		require.NoError(t, err)
		a.sync()
		_, has := a.blocked.Load().ids["BAD2"]
		require.False(t, has)

		require.NoError(t, s.Set(versionKey, "v2"))
		a.sync()
		_, has = a.blocked.Load().ids["BAD2"]
		require.True(t, has)
		require.Equal(t, "v2", copyVersion(a))
	})

	t.Run("redis lost its data", func(t *testing.T) {
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1", "BAD1")
		a := newCopyAccess(t, s.Addr(), "")
		a.sync()

		s.FlushAll()
		a.sync()

		// Redis says "not blocked" for everyone now; the copy must win.
		require.EqualError(t, a.Check("live/BAD1"), "stream 'BAD1' is blocked")
		require.NoError(t, a.Check("live/CAM1"))

		setBlocklist(t, s, "v2", "BAD2")
		a.sync()
		require.NoError(t, a.Check("live/BAD1"))
		require.Error(t, a.Check("live/BAD2"))
	})

	t.Run("an emptied list with a new version is real", func(t *testing.T) {
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1", "BAD1")
		a := newCopyAccess(t, s.Addr(), "")
		a.sync()

		setBlocklist(t, s, "v2")
		a.sync()
		s.Close()

		require.NoError(t, a.Check("live/BAD1"))
	})

	t.Run("a blocked camera is refused before the copy catches up", func(t *testing.T) {
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1")
		a := newCopyAccess(t, s.Addr(), "")
		a.sync()

		_, err := s.SAdd(blockKey, "NEW")
		require.NoError(t, err)

		require.Error(t, a.Check("live/NEW"))
	})

	t.Run("a sync failure keeps the copy", func(t *testing.T) {
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1", "BAD1")
		a := newCopyAccess(t, s.Addr(), "")
		a.sync()

		s.Close()
		a.sync()

		require.Equal(t, "v1", copyVersion(a))
	})
}

func TestBlocklistFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "blocklist-copy.json")

	s := miniredis.RunT(t)
	addr := s.Addr()
	setBlocklist(t, s, "v1", "BAD1")
	a := newCopyAccess(t, addr, file)
	a.sync()
	s.Close()

	t.Run("a restart while redis is down uses the file", func(t *testing.T) {
		b := newCopyAccess(t, addr, file)
		require.EqualError(t, b.Check("live/BAD1"), "stream 'BAD1' is blocked")
		require.NoError(t, b.Check("live/CAM1"))
	})

	t.Run("an unchanged version is not downloaded again", func(t *testing.T) {
		s2 := miniredis.RunT(t)
		require.NoError(t, s2.Set(versionKey, "v1"))
		b := newCopyAccess(t, s2.Addr(), file)
		b.sync()
		_, has := b.blocked.Load().ids["BAD1"]
		require.True(t, has)
	})

	t.Run("a damaged file is ignored", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "blocklist-copy.json")
		require.NoError(t, os.WriteFile(bad, []byte("{"), 0o600))
		b := newCopyAccess(t, addr, bad)
		require.Nil(t, b.blocked.Load())
		require.Error(t, b.Check("live/CAM1"))
	})
}

// hungRedis accepts connections and never answers, like Redis behind a stalled network:
// lookups end in timeouts rather than a refused connection.
func hungRedis(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { l.Close() }) //nolint:errcheck

	go func() {
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				c.Close() //nolint:errcheck
			}
		}()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
		}
	}()

	return l.Addr().String()
}

func TestBlocklistRedisHangs(t *testing.T) {
	t.Run("the copy answers", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "blocklist-copy.json")
		s := miniredis.RunT(t)
		setBlocklist(t, s, "v1", "BAD1")
		newCopyAccess(t, s.Addr(), file).sync()

		a := newCopyAccess(t, hungRedis(t), file)
		require.EqualError(t, a.Check("live/BAD1"), "stream 'BAD1' is blocked")
		require.NoError(t, a.Check("live/CAM1"))
	})

	t.Run("without a copy every camera is refused", func(t *testing.T) {
		a := newCopyAccess(t, hungRedis(t), "")
		require.EqualError(t, a.Check("live/CAM1"), "blocklist unavailable, refusing stream 'CAM1'")
	})
}

func TestBlocklistRedisLostDataWithoutCopy(t *testing.T) {
	s := miniredis.RunT(t)
	a := newCopyAccess(t, s.Addr(), "")
	a.sync()

	require.EqualError(t, a.Check("live/CAM1"), "blocklist unavailable, refusing stream 'CAM1'")

	setBlocklist(t, s, "v1", "BAD1")
	a.sync()
	require.NoError(t, a.Check("live/CAM1"))
	require.Error(t, a.Check("live/BAD1"))
}

func TestBlocklistSyncLoop(t *testing.T) {
	s := miniredis.RunT(t)
	setBlocklist(t, s, "v1", "BAD1")

	a := &Access{
		RedisAddress:  s.Addr(),
		BlockKey:      blockKey,
		PathPrefix:    "live/",
		SyncBlocklist: true,
		Parent:        test.NilLogger,
	}
	a.Initialize()

	require.Eventually(t, func() bool { return copyVersion(a) == "v1" }, 5*time.Second, 10*time.Millisecond)

	// Close stops the loop: a config reload replaces Access, and a leaked loop would
	// keep polling the old address.
	a.Close()
	select {
	case <-a.done:
	default:
		t.Fatal("sync loop still running")
	}
}
