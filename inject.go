package dopbase

import (
	"fmt"
	"strings"
)

// InjectOptions controls Client.Inject.
type InjectOptions struct {
	// Override replaces variables that are already set.
	Override bool
	// Only injects just these keys.
	Only []string
	// Exclude never injects these keys.
	Exclude []string
	// Prefix injects only keys that start with it.
	Prefix string
	// Allow lists code-loading names (LD_PRELOAD, NODE_OPTIONS, …) to inject anyway.
	Allow []string
	// KeepToken leaves DOPBASE_TOKEN in the environment after injecting.
	KeepToken bool
	// Sync writes later changes into the environment too, from the
	// goroutine that refreshes. Under cgo, C code reading the environment
	// at the same time can race with it.
	Sync bool
}

// reserved are the names `dopbase run` refuses to inject from stored secrets.
var (
	reserved         = map[string]bool{"PATH": true, "HOME": true, "PS1": true, "PS2": true}
	reservedPrefixes = []string{"DOPBASE_", "XDG_", "LC_"}
	// codeLoading are names that make a program load extra code.
	codeLoading = map[string]bool{
		"LD_PRELOAD":            true,
		"LD_LIBRARY_PATH":       true,
		"DYLD_INSERT_LIBRARIES": true,
		"DYLD_LIBRARY_PATH":     true,
		"NODE_OPTIONS":          true,
		"PERL5OPT":              true,
		"PYTHONWARNINGS":        true,
		"BASH_ENV":              true,
		"PROMPT_COMMAND":        true,
		"JAVA_TOOL_OPTIONS":     true,
		"PHPRC":                 true,
	}
)

type injectResult struct {
	set []string
	// blocked are code-loading names skipped because Allow didn't list them.
	blocked []string
}

// inject copies values into env. Keys it set earlier (owned) may be replaced
// or removed on a later sync; anything else is left alone unless Override is on.
func inject(env envVars, values map[string]string, opts InjectOptions, owned map[string]bool) (injectResult, error) {
	var result injectResult
	only := toSet(opts.Only)
	exclude := toSet(opts.Exclude)
	allow := toSet(opts.Allow)
	wanted := func(key string) bool {
		if (opts.Only != nil && !only[key]) || exclude[key] || reserved[key] {
			return false
		}
		if opts.Prefix != "" && !strings.HasPrefix(key, opts.Prefix) {
			return false
		}
		for _, prefix := range reservedPrefixes {
			if strings.HasPrefix(key, prefix) {
				return false
			}
		}
		return true
	}

	for _, key := range sortedKeys(values) {
		if !wanted(key) {
			continue
		}
		if codeLoading[key] && !allow[key] {
			result.blocked = append(result.blocked, key)
			continue
		}
		if _, set := env.Lookup(key); set && !opts.Override && !owned[key] {
			continue
		}
		if err := env.Set(key, values[key]); err != nil {
			return result, err
		}
		owned[key] = true
		result.set = append(result.set, key)
	}
	for key := range owned {
		if _, ok := values[key]; !ok {
			if err := env.Unset(key); err != nil {
				return result, err
			}
			delete(owned, key)
		}
	}
	return result, nil
}

func toSet(keys []string) map[string]bool {
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		set[k] = true
	}
	return set
}

// Inject copies the values into the process environment, for code that reads
// os.Getenv. It leaves variables that are already set alone unless Override
// is on, and never sets PATH, HOME, PS1, PS2 or names starting with DOPBASE_,
// XDG_ or LC_. Names that make a program load extra code are skipped with a
// warning unless listed in Allow. Afterwards DOPBASE_TOKEN is removed from the
// environment, so child processes can't read it, unless KeepToken is on.
//
// The environment is shared by the whole process: call Inject at startup,
// before other goroutines read it.
func (c *Client) Inject(opts InjectOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == nil {
		return notLoadedError()
	}
	if err := c.injectLocked(opts); err != nil {
		return &Error{kind: ErrConfig, Code: "INJECT_FAILED", msg: "Couldn't write the secrets into the environment.", err: err}
	}
	if opts.Sync {
		synced := opts
		c.sync = &synced
	}
	return nil
}

func (c *Client) injectLocked(opts InjectOptions) error {
	result, err := inject(c.env, c.values, opts, c.injected)
	if err != nil {
		return err
	}
	if len(result.blocked) > 0 {
		c.warn("Not injecting " + strings.Join(result.blocked, ", ") +
			": these names load extra code. List them in InjectOptions.Allow to inject them anyway.")
	}
	if !opts.KeepToken {
		if err := takeEnv(c.env, "DOPBASE_TOKEN"); err != nil {
			return err
		}
	}
	c.debug(fmt.Sprintf("injected %d variables into the environment", len(result.set)))
	return nil
}
