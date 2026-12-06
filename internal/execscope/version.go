package execscope

import (
	"runtime/debug"
	"strings"
)

const goagentModulePath = "github.com/kart-io/goagent"

// BuildVersion returns the compiled goagent module version from Go build info,
// falling back to "dev" when unavailable (e.g., local development builds).
func BuildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info == nil {
		return "dev"
	}
	if info.Main.Path == goagentModulePath && validBuildVersion(info.Main.Version) {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep != nil && dep.Path == goagentModulePath && validBuildVersion(dep.Version) {
			return dep.Version
		}
	}
	return "dev"
}

func validBuildVersion(v string) bool {
	return v != "" && v != "(devel)" && strings.TrimSpace(v) == v
}
