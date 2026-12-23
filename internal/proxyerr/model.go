package proxyerr

import (
	"net/http"
	"regexp"
	"strconv"
)

// refusedModelRe is Teleport's own refusal, which quotes the name with
// Go's %q: `requested model "some-model" is not supported`, or
// `requested model "" is not supported` for an omitted one on a gateway
// with no fallback to send it to. Newer clusters go on to list the models
// they serve (". Use one of the allowed models instead: a, b").
var refusedModelRe = regexp.MustCompile(`^requested model ("(?:[^"\\]|\\.)*") is not supported(?:\.|$)`)

// RefusedModel reports whether an error reply is Teleport refusing a model
// the cluster doesn't serve, and which. It takes the reply's status and
// its error.message. Teleport decides this before it reserves any quota,
// so the refusal costs nothing.
//
// The circuit breaker and prism's probes share it because the wording is
// Teleport's to change: with a copy each, one followed a change and the
// other didn't. TestLiveRefusedModel checks it against a real gateway.
func RefusedModel(status int, message string) (model string, ok bool) {
	if status != http.StatusBadRequest {
		return "", false
	}
	m := refusedModelRe.FindStringSubmatch(message)
	if m == nil {
		return "", false
	}
	model, err := strconv.Unquote(m[1])
	return model, err == nil
}
