#!/usr/bin/env bash
#
# release-check.sh — checks that a tag may be released (ADR-0018) and
# writes the release notes: the tag's CHANGELOG section.
#
# Usage: scripts/release-check.sh v0.1.0 NOTES_FILE
#
# Checks: the tag is vMAJOR.MINOR.PATCH and signed by a key in
# .github/release-signers.asc; CHANGELOG.md has a section
# "## MAJOR.MINOR.PATCH"; the Helm chart's appVersion is that version and
# its image repository is the published one; the tagged commit is on
# origin/main.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${REPO_ROOT}"
TAG="${1:?usage: release-check.sh TAG NOTES_FILE}"
NOTES="${2:?usage: release-check.sh TAG NOTES_FILE}"
IMAGE_REPO=ghcr.io/vibed-project/stewardd
CHART=deploy/helm/steward

fail() { echo "release-check: $*" >&2; exit 1; }

[[ "${TAG}" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || fail "tag ${TAG} is not vMAJOR.MINOR.PATCH"
VERSION="${TAG#v}"

# A signed annotated tag, by a release signer. The check uses a throwaway
# keyring holding only .github/release-signers.asc, so a key that merely
# happens to be in the caller's keyring does not count.
[[ "$(git cat-file -t "${TAG}" 2>/dev/null)" == tag ]] || fail "${TAG} is not an annotated tag (create it with git tag -s)"
GNUPGHOME="$(mktemp -d)"
export GNUPGHOME
trap 'rm -rf "${GNUPGHOME}"' EXIT
gpg --batch --quiet --import .github/release-signers.asc 2>/dev/null || fail "cannot import .github/release-signers.asc"
git verify-tag "${TAG}" >/dev/null 2>&1 || fail "${TAG} is not signed by a key in .github/release-signers.asc (create it with git tag -s)"

# The section runs from its heading to the next "## " heading.
awk -v h="## ${VERSION}" '
	$0 == h || index($0, h " ") == 1 { on = 1; next }
	on && /^## / { exit }
	on { print }
' CHANGELOG.md > "${NOTES}"
grep -q '[^[:space:]]' "${NOTES}" || fail "CHANGELOG.md has no section \"## ${VERSION}\" (or it is empty)"

app="$(sed -n 's/^appVersion: *"\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "${CHART}/Chart.yaml")"
[[ "${app}" == "${VERSION}" ]] || fail "${CHART}/Chart.yaml appVersion is \"${app}\", want \"${VERSION}\""
repo="$(sed -n 's/^  repository: *//p' "${CHART}/values.yaml" | head -1)"
[[ "${repo}" == "${IMAGE_REPO}" ]] || fail "${CHART}/values.yaml image.repository is \"${repo}\", want ${IMAGE_REPO}"

git merge-base --is-ancestor "${TAG}^{commit}" origin/main || fail "${TAG} is not on origin/main"
echo "release-check: ${TAG} ok"
