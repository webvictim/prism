// Package live runs prism against a real cluster. Its tests are behind
// the `live` build tag and spend real tokens: see live_test.go, and
// "Live tests" in docs/dev/testing.md.
//
//	PRISM_LIVE_PROXY=… TELEPORT_IDENTITY_FILE=… go test -tags live -v ./live/
package live
