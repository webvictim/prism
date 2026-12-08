#!/bin/sh
# Does the Pi on PATH accept the models.json prism writes from Pi's live
# model catalog? Pi publishes its catalog apart from its releases, and a
# catalog value the installed Pi refuses in models.json once made Pi
# reject the whole file (#39). Run nightly by .github/workflows/pi-compat.yml.
#
#   tools/pi-compat.sh <prism binary>
#
# Everything happens in a scratch HOME, config and Pi directory: no
# cluster, no daemon, no tokens. It fails when Pi reports a models.json
# error, and warns (a GitHub annotation) when prism had to leave out
# catalog values to avoid one.
set -eu

prism=$1
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
export HOME="$scratch/home" XDG_CONFIG_HOME="$scratch/config" PI_CODING_AGENT_DIR="$scratch/pi"
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$PI_CODING_AGENT_DIR"
unset PI_OFFLINE ANTHROPIC_API_KEY OPENAI_API_KEY ANTHROPIC_AUTH_TOKEN

echo "Pi $(pi --version), $("$prism" version)"

# Pi fetches a provider's catalog only when it has a key for it.
ANTHROPIC_API_KEY=teleport OPENAI_API_KEY=teleport pi update --models

"$prism" setup pi 2>"$scratch/setup.log" || { cat "$scratch/setup.log"; exit 1; }
cat "$scratch/setup.log"

PI_OFFLINE=1 pi --list-models >"$scratch/list.out" 2>"$scratch/list.err" || true
if grep -q "models.json error" "$scratch/list.err"; then
	echo "::error::Pi $(pi --version) refuses the models.json prism wrote"
	cat "$scratch/list.err"
	exit 1
fi

if left=$(grep "left out" "$scratch/setup.log"); then
	echo "::warning::prism worked around Pi's catalog: ${left#prism: }"
fi
echo "ok: Pi accepts prism's models.json"
