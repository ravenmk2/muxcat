// Package upgrade implements muxcat's self-update: querying GitHub
// releases, downloading release assets with retries, verifying them
// against checksums.txt, and atomically replacing the running binary.
package upgrade

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ravenmk2/muxcat/internal/output"
)

// DevVersion is the version of local (non-release) builds. A dev build is
// always considered upgradable.
const DevVersion = "dev"

// normalizeVersion strips whitespace and a leading "v" (tags are v0.1.0,
// assets and main.version carry 0.1.0).
func normalizeVersion(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

// Both discovery paths must return a canonical vX.Y.Z tag before it can
// become part of a URL or a local filename.
func stableRelease(tag string) *Release {
	version, ok := strings.CutPrefix(tag, "v")
	if !ok {
		return nil
	}
	if _, err := parseVersion(version); err != nil {
		return nil
	}
	return &Release{Tag: tag, Version: version}
}

// Explicit pins can also select prereleases and builds.
var pinnedVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func pinnedRelease(input string) (*Release, error) {
	version := normalizeVersion(input)
	if !pinnedVersion.MatchString(version) {
		return nil, output.NewError(output.CodeConfigInvalid, "invalid --version", "use a release version such as v1.2.3")
	}
	return &Release{Tag: "v" + version, Version: version}, nil
}

// compareVersions compares two x.y.z versions numerically, returning -1, 0
// or 1. Non-semver input yields an error; callers fall back to inequality.
func compareVersions(a, b string) (int, error) {
	pa, err := parseVersion(normalizeVersion(a))
	if err != nil {
		return 0, err
	}
	pb, err := parseVersion(normalizeVersion(b))
	if err != nil {
		return 0, err
	}
	for i := range pa {
		switch {
		case pa[i] < pb[i]:
			return -1, nil
		case pa[i] > pb[i]:
			return 1, nil
		}
	}
	return 0, nil
}

func parseVersion(v string) ([3]int, error) {
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, fmt.Errorf("not a x.y.z version: %q", v)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || strconv.Itoa(n) != p {
			return out, fmt.Errorf("not a x.y.z version: %q", v)
		}
		out[i] = n
	}
	return out, nil
}
