package imports

import (
	"context"
	"strings"
	"sync"
)

// ParseSwiftModules reads the output of `swiftc -parse -emit-imported-modules FILE`:
// one module name per line. Other lines (a warning) are ignored.
func ParseSwiftModules(file string, out []byte) []Import {
	var res []Import
	seen := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		m := strings.TrimSpace(line)
		if m == "" || strings.ContainsAny(m, " \t:/\\") || seen[m] {
			continue
		}
		seen[m] = true
		res = append(res, Import{File: file, Target: m, External: true})
	}
	return res
}

// Swift runs `swiftc -parse -emit-imported-modules` for each file (four at a time).
// Modules are external; the tool gives no file edges and no line numbers. A file the
// compiler cannot parse contributes nothing.
func Swift(ctx context.Context, env Env, files []string) ([]Import, error) {
	env = env.WithDefaults()
	bin, err := env.Look("swiftc")
	if err != nil {
		return nil, ErrToolMissing
	}
	results := make([][]Import, len(files))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, f string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			out, err := env.run(ctx, env.Root, bin, "-parse", "-emit-imported-modules", f)
			if err != nil {
				return
			}
			results[i] = ParseSwiftModules(f, out)
		}(i, f)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var res []Import
	for _, r := range results {
		res = append(res, r...)
	}
	return res, nil
}
