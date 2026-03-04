package maps

import (
	"os"
	"strings"
	"sync"
)

var verboseOnce sync.Once
var verboseEnabled bool

// VerboseEnabled returns true when MAPS_VERBOSE / LOG_VERBOSE / DEBUG_MAPS are set.
func VerboseEnabled() bool {
	verboseOnce.Do(func() {
		verboseEnabled = parseEnvBool("MAPS_VERBOSE") || parseEnvBool("LOG_VERBOSE") || parseEnvBool("DEBUG_MAPS")
	})
	return verboseEnabled
}

func parseEnvBool(key string) bool {
	val := strings.TrimSpace(os.Getenv(key))
	if val == "" {
		return false
	}
	switch strings.ToLower(val) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}
