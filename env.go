package dopbase

import (
	"os"
	"sync"
)

// taken holds variables that Inject removed from the process environment.
// A later Client in the same process still finds DOPBASE_TOKEN here, while
// child processes and libraries reading os.Getenv don't.
var taken = struct {
	sync.Mutex
	values map[string]string
}{values: map[string]string{}}

// readEnv returns name from the process environment, then from what Inject
// took. An empty value counts as unset.
func readEnv(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	taken.Lock()
	defer taken.Unlock()
	return taken.values[name]
}

func takeEnv(env envVars, name string) error {
	value, ok := env.Lookup(name)
	if !ok {
		return nil
	}
	taken.Lock()
	taken.values[name] = value
	taken.Unlock()
	return env.Unset(name)
}

// envVars is the process environment, swapped for a map in tests.
type envVars interface {
	Lookup(key string) (string, bool)
	Set(key, value string) error
	Unset(key string) error
}

type osEnv struct{}

func (osEnv) Lookup(key string) (string, bool) { return os.LookupEnv(key) }
func (osEnv) Set(key, value string) error      { return os.Setenv(key, value) }
func (osEnv) Unset(key string) error           { return os.Unsetenv(key) }
