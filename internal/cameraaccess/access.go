// Package cameraaccess checks cameras against Redis sets maintained by the orchestrator:
// a blocklist of stream IDs that may not publish, and which application owns each camera.
package cameraaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/bluenviron/mediamtx/internal/logger"
)

const (
	lookupTimeout = 2 * time.Second
	ownedCacheTTL = 24 * time.Hour

	// the version is read this often; the list itself only when its version changed.
	blocklistPollPeriod  = 10 * time.Second
	blocklistSyncTimeout = 10 * time.Second
	// the orchestrator writes a new random version with every change to the blocklist.
	blocklistVersionSuffix = ":version"
)

type blocklist struct {
	version string
	ids     map[string]struct{}
}

func newBlocklist(version string, ids []string) *blocklist {
	l := &blocklist{version: version, ids: make(map[string]struct{}, len(ids))}
	for _, id := range ids {
		l.ids[id] = struct{}{}
	}
	return l
}

func (l *blocklist) check(streamID string) error {
	if _, ok := l.ids[streamID]; ok {
		return fmt.Errorf("stream '%s' is blocked", streamID)
	}
	return nil
}

type blocklistFile struct {
	Version   string   `json:"version"`
	StreamIDs []string `json:"streamIDs"`
}

// Access reads the orchestrator's camera sets.
type Access struct {
	RedisAddress  string
	RedisPassword string
	RedisDB       int
	// BlockKey is the set of stream IDs that may not publish.
	BlockKey string
	// OwnerKey prefixes the sets <OwnerKey>:owned:<key ID> of cameras each application owns.
	OwnerKey   string
	PathPrefix string
	// ExemptKeys may read any camera, like the orchestrator's key.
	ExemptKeys []string
	// SyncBlocklist keeps a copy of the blocklist, used when Redis cannot answer.
	SyncBlocklist bool
	// BlocklistFile stores the copy, so a server that restarts while Redis is unreachable
	// still refuses blocked cameras. Empty keeps the copy in memory only.
	BlocklistFile string
	Parent        logger.Writer

	client *redis.Client
	owned  sync.Map

	blocked atomic.Pointer[blocklist]
	// set while the version is missing: Redis lost its data, so until the orchestrator
	// rebuilds the set, its "not blocked" answers are wrong.
	redisWiped  atomic.Bool
	usingCopy   atomic.Bool
	syncFailing bool

	ctx       context.Context
	ctxCancel func()
	done      chan struct{}
}

// Initialize creates the Redis client. Connections are established on first use,
// so a Redis outage at boot does not prevent the server from starting.
func (a *Access) Initialize() {
	a.client = redis.NewClient(&redis.Options{
		Addr:         a.RedisAddress,
		Password:     a.RedisPassword,
		DB:           a.RedisDB,
		DialTimeout:  lookupTimeout,
		ReadTimeout:  lookupTimeout,
		WriteTimeout: lookupTimeout,
	})

	a.ctx, a.ctxCancel = context.WithCancel(context.Background())
	a.done = make(chan struct{})

	if !a.SyncBlocklist {
		close(a.done)
		return
	}

	a.loadFile()
	go a.run()
}

// Close stops the blocklist sync and closes the Redis client.
func (a *Access) Close() {
	a.ctxCancel()
	<-a.done
	a.client.Close() //nolint:errcheck
}

// Check returns an error when the camera publishing to pathName is blocked.
// It performs network I/O and must not be called from the path manager loop.
//
// Redis answers while it can, so a camera blocked a moment ago is refused at once. When it
// cannot, the copy answers. A server without a copy refuses every camera: they reconnect
// through DNS to a server that has one, while letting them in would let in every
// blocked camera.
func (a *Access) Check(pathName string) error {
	streamID := strings.TrimPrefix(pathName, a.PathPrefix)
	list := a.blocked.Load()

	if a.redisWiped.Load() {
		if list != nil {
			return list.check(streamID)
		}
		return fmt.Errorf("blocklist unavailable, refusing stream '%s'", streamID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()

	blocked, err := a.client.SIsMember(ctx, a.BlockKey, streamID).Result()
	if err != nil {
		if list != nil {
			// Error, because the shipped logLevel hides warnings.
			if !a.usingCopy.Swap(true) {
				a.Parent.Log(logger.Error, "[camera access] Redis cannot answer, checking cameras against "+
					"the blocklist copy (%d cameras): %v", len(list.ids), err)
			}
			return list.check(streamID)
		}
		a.Parent.Log(logger.Error, "[camera access] refusing '%s': Redis cannot answer and there is "+
			"no blocklist copy yet: %v", pathName, err)
		return fmt.Errorf("blocklist unavailable, refusing stream '%s'", streamID)
	}
	if a.usingCopy.Swap(false) {
		a.Parent.Log(logger.Error, "[camera access] Redis answers again, checking cameras against it")
	}

	if blocked {
		return fmt.Errorf("stream '%s' is blocked", streamID)
	}
	return nil
}

func (a *Access) run() {
	defer close(a.done)

	a.sync()

	ticker := time.NewTicker(blocklistPollPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			a.sync()
		case <-a.ctx.Done():
			return
		}
	}
}

// sync downloads the blocklist when its version changed, and keeps the copy on any failure.
func (a *Access) sync() {
	ctx, cancel := context.WithTimeout(a.ctx, blocklistSyncTimeout)
	defer cancel()

	// the version is read before the list: if the list changes in between, the next sync
	// sees a newer version and downloads it again.
	version, err := a.client.Get(ctx, a.BlockKey+blocklistVersionSuffix).Result()
	if errors.Is(err, redis.Nil) {
		a.syncSucceeded()
		if !a.redisWiped.Swap(true) {
			a.Parent.Log(logger.Error, "[camera access] the blocklist version is missing from Redis: "+
				"until the orchestrator rebuilds the list, cameras are checked against the copy")
		}
		return
	}
	if err != nil {
		a.syncFailed(err)
		return
	}
	if a.redisWiped.Swap(false) {
		a.Parent.Log(logger.Error, "[camera access] the blocklist version is back in Redis")
	}

	if current := a.blocked.Load(); current != nil && current.version == version {
		a.syncSucceeded()
		return
	}

	ids, err := a.client.SMembers(ctx, a.BlockKey).Result()
	if err != nil {
		a.syncFailed(err)
		return
	}
	a.syncSucceeded()

	a.blocked.Store(newBlocklist(version, ids))
	a.Parent.Log(logger.Info, "[camera access] blocklist copy updated: %d cameras", len(ids))
	a.saveFile(version, ids)
}

func (a *Access) syncFailed(err error) {
	if !a.syncFailing {
		a.syncFailing = true
		a.Parent.Log(logger.Error, "[camera access] keeping the last blocklist copy: %v", err)
	}
}

func (a *Access) syncSucceeded() {
	a.syncFailing = false
}

func (a *Access) loadFile() {
	if a.BlocklistFile == "" {
		return
	}

	data, err := os.ReadFile(a.BlocklistFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			a.Parent.Log(logger.Error, "[camera access] could not read the blocklist copy: %v", err)
		}
		return
	}

	var f blocklistFile
	err = json.Unmarshal(data, &f)
	if err != nil || f.Version == "" {
		a.Parent.Log(logger.Error, "[camera access] ignoring the blocklist copy in '%s': not a valid copy",
			a.BlocklistFile)
		return
	}

	a.blocked.Store(newBlocklist(f.Version, f.StreamIDs))
}

// saveFile writes a temporary file and renames it, so a crash never leaves half a copy.
func (a *Access) saveFile(version string, ids []string) {
	if a.BlocklistFile == "" {
		return
	}

	data, err := json.Marshal(blocklistFile{Version: version, StreamIDs: ids})
	if err == nil {
		tmp := a.BlocklistFile + ".tmp"
		err = os.WriteFile(tmp, data, 0o600)
		if err == nil {
			err = os.Rename(tmp, a.BlocklistFile)
		}
	}
	if err != nil {
		a.Parent.Log(logger.Error, "[camera access] could not save the blocklist copy: %v", err)
	}
}

// CheckViewToken returns an error when a token signed with keyID cannot read pathName.
// Each application has its own key, so a key stolen from one must not open another's
// cameras. Like Check, it performs network I/O.
func (a *Access) CheckViewToken(keyID string, pathName string) error {
	if slices.Contains(a.ExemptKeys, keyID) {
		return nil
	}

	streamID, ok := strings.CutPrefix(pathName, a.PathPrefix)
	if !ok || streamID == "" {
		return fmt.Errorf("path '%s' is not a registered stream path", pathName)
	}

	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()

	cacheKey := keyID + "/" + streamID

	owned, err := a.client.SIsMember(ctx, a.OwnerKey+":owned:"+keyID, streamID).Result()
	if err != nil {
		// never let unknown pairs in: during an outage any application's key would open
		// any camera. Pairs already seen keep working, so viewers survive a Redis outage.
		if seenAt, ok := a.owned.Load(cacheKey); ok && time.Since(seenAt.(time.Time)) < ownedCacheTTL {
			return nil
		}
		return fmt.Errorf("camera ownership unavailable: %w", err)
	}
	if !owned {
		a.owned.Delete(cacheKey)
		return fmt.Errorf("key '%s' does not own stream '%s'", keyID, streamID)
	}

	a.owned.Store(cacheKey, time.Now())
	return nil
}
