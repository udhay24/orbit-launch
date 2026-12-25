#!/usr/bin/env bash
#
# Layer 1 of the pre-merge suite: verify the orbit-launch fork delta survived an
# upstream merge. Static grep checks only — no build — so it runs in seconds.
#
# Each sentinel is a distinctive string from one of the 6 custom changes. If an
# upstream merge restores a stock file, the sentinel disappears and this fails,
# naming exactly which patch was clobbered.
#
# Spec: docs/superpowers/specs/2026-06-07-pre-merge-test-suite-design.md
# Delta inventory: memory project-fork-delta.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

fail=0
pass() { printf '  \033[32m✓\033[0m %s\n' "$1"; }
bad()  { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=1; }

# contains FILE SUBSTRING LABEL — fail if SUBSTRING is absent from FILE.
contains() {
  if [ -f "$1" ] && grep -qF -- "$2" "$1"; then pass "$3"; else bad "$3 — expected \"$2\" in $1"; fi
}

# absent FILE SUBSTRING LABEL — fail if SUBSTRING is present in FILE.
absent() {
  if [ -f "$1" ] && grep -qF -- "$2" "$1"; then bad "$3 — unexpected \"$2\" in $1"; else pass "$3"; fi
}

# exists FILE LABEL — fail if FILE is missing.
exists() {
  if [ -f "$1" ]; then pass "$2"; else bad "$2 — missing $1"; fi
}

echo "== gortmplib replace directive =="
contains go.mod "replace github.com/bluenviron/gortmplib => ./gortmplib-patched" \
  "go.mod points gortmplib at ./gortmplib-patched"

echo "== gortmplib camera patches (5 files) =="
G=gortmplib-patched
contains "$G/pkg/handshake/c0s0.go"        "Accept any version"                                "c0s0: accept any RTMP version"
contains "$G/pkg/handshake/handshake.go"   "Bundle S0+S1+S2 into a single write"               "handshake: bundled S0+S1+S2 write"
contains "$G/pkg/rawmessage/reader.go"     "type 1 chunks without a prior type 0"              "rawmessage: lenient chunk handling"
contains "$G/reader.go"                    "missing AVC config"                                "reader: H264 nil-guard"
contains "$G/reader.go"                    "missing HEVC config"                               "reader: H265 nil-guard"
absent   "$G/reader.go"                    "should not happen"                                 "reader: panic(\"should not happen\") removed"
contains "$G/server_conn.go"               "construct from app"                                "server_conn: synthesize missing tcURL"

echo "== publisher limits =="
contains internal/conf/conf.go        "MaxPublishers"       "conf: MaxPublishers field"
contains internal/conf/conf.go        "PublisherHysteresis" "conf: PublisherHysteresis field"
contains internal/core/path_manager.go "publisherLimitHit"  "path_manager: publisher-limit logic"
contains mediamtx.yml                 "maxPublishers"       "mediamtx.yml: maxPublishers key"
contains mediamtx.yml                 "publisherHysteresis" "mediamtx.yml: publisherHysteresis key"

echo "== stream registry =="
exists   internal/streamregistry/registry.go "streamregistry package present"
contains internal/conf/conf.go "StreamRegistry"        "conf: StreamRegistry fields"
contains mediamtx.yml          "streamRegistry"        "mediamtx.yml: streamRegistry key"

echo "== publish blocklist =="
exists   internal/cameraaccess/access.go "cameraaccess package present"
contains internal/core/path_manager.go "checkPublishBlocklist" "path_manager: publish blocklist hook"
contains mediamtx.yml "publishBlocklist" "mediamtx.yml: publishBlocklist key"
contains internal/core/path_manager.go "checkViewTokenOwner" "path_manager: view token owner hook"
contains internal/auth/manager.go "refreshJWKSInBackground" "auth: background JWKS refresh"
contains internal/auth/manager.go "matchesPermission(m.JWTExclude, req)" "auth: authJWTExclude honoured (upstream deprecated it in v1.23.0; cameras publish without a token through it)"
contains internal/auth/manager.go "(tokenInHTTPQuery && isHTTP(req))" "auth: token in the HTTP query honoured (upstream deprecated it; HLS URLs carry ?jwt=)"
contains mediamtx.yml "authJWTInHTTPQuery: true" "mediamtx.yml: authJWTInHTTPQuery on"
contains internal/core/conf_redact.go "c.StreamRegistryPassword = redactSecretString" "api: Redis passwords redacted in /config/global/get"
contains internal/core/conf_redact.go 'restoreStringField(rv, "BackendRedisPassword"' "api: redacted Redis passwords restored on patch"

echo "== dynamic origins =="
exists   internal/dynamicorigins/origins.go "dynamicorigins package present"
contains internal/protocols/httpp/handler_origin.go "dynamicAllowOrigins" "httpp: dynamic origins hook"
contains internal/core/core.go "dynamicOrigins" "core: dynamic origins wiring"

echo "== hls timestamp jumps =="
exists   internal/protocols/hls/timestamp_rebaser.go "hls: timestamp rebaser present"
contains internal/protocols/hls/from_stream.go "rb.rebase(u.PTS, track.ClockRate)" "hls: writes go through the rebaser"
contains internal/protocols/hls/from_stream.go "rb := newRebaser()" "hls: one rebaser per track (a shared one crashes cameras whose audio runs apart from video)"
exists   internal/protocols/hls/stall_replay.go "hls: stall replay present"
contains internal/protocols/hls/from_stream.go "routeTrack(sr" "hls: writes go through the stall replay"
contains internal/servers/hls/session.go "addSession(strings.HasPrefix(res.AuthRes.User, \"service:\"))" "hls: sessions counted, services excluded from replay"
contains internal/conf/conf.go "HLSStallReplay" "conf: HLSStallReplay fields"
contains mediamtx.yml "hlsStallReplay" "mediamtx.yml: hlsStallReplay key"
contains mediamtx.yml "hlsVideoOnly: yes" "mediamtx.yml: hlsVideoOnly on (cameras with audio far from video never start in hls.js)"
contains internal/servers/hls/server.go "func (s *Server) wantsAudio" "hls: audio on request (?audio=1) while hlsVideoOnly is on"
contains internal/servers/hls/index.html "params.set(\"audio\", \"1\")" "hls page: asks for audio when the viewer unmutes"
echo "== upstream features kept off =="
contains mediamtx.yml "ui: false" "mediamtx.yml: web UI off (upstream v1.23.0 feature, opens :8050)"

echo "== chaos suite present =="
exists .ai/chaos_test.py "chaos suite present"

if [ "$fail" -ne 0 ]; then
  printf '\n\033[31mFORK DELTA CHECK FAILED\033[0m — an upstream merge likely clobbered a custom patch above.\n'
  exit 1
fi
printf '\n\033[32mFork delta intact.\033[0m\n'
