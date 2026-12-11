// Command fulltest runs on this machine what CI's whole matrix runs on a
// platform, one step after another:
//
//	go run ./internal/fulltest
//
// A pull request's checks on GitHub are a few jobs, each of which tests
// something no other does (.github/workflows/ci.yml), so that they are done
// in minutes. This is the rest, for the machine the work is done on, and
// above all for the system codecs of a Mac and of a Windows machine, which
// no runner has in full (graphics processors, the HEVC decoder on Windows).
//
// The steps are gofmt, then go vet and the suite for each of three builds:
//
//	default  the build as it is
//	simd     GOEXPERIMENT=simd: the vector kernels, which must be the code
//	         that ran (GOVIDEO_REQUIRE_VECTOR)
//	purego   the same with -tags purego: the scalar kernels of that build
//
// and last, where GOVIDEO_TEST_MEDIA names a folder of real files, the
// corpus (TestRealMedia), once. The suite is run through testreport, so each
// run lists the tests that skipped, and with -count=1, so every test runs
// and none is passed from go test's cache: the system codecs, a driver or
// ffmpeg may have changed since. (It is faster as well. To keep a result, go
// test looks again at every file the tests looked at, and on a Windows
// machine that took two to seven minutes for each build, where the tests
// themselves take two.) The oracle is strict
// (GOVIDEO_ORACLE_STRICT): a test that cannot run for want of ffmpeg or of
// one of its encoders fails. With -lenient it skips. -only picks builds
// ("-only default,simd").
//
// A step that fails does not stop the ones after it. The last lines say how
// each step went, and the exit status is 1 if any failed.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

// step is one command and what it is called in the summary.
type step struct {
	name string
	args []string // the command
	env  []string // variables set for it; "NAME=" with no value unsets NAME
	// quiet is a command that passes by printing nothing (gofmt -l).
	quiet bool
}

// builds are the three ways the module is built and tested.
var builds = []string{"default", "simd", "purego"}

// plan returns the steps for the builds named (nil: all three). media is
// the folder of real files, or "".
func plan(only []string, lenient bool, media string) []step {
	strict := "GOVIDEO_ORACLE_STRICT=1"
	if lenient {
		strict = "GOVIDEO_ORACLE_STRICT="
	}
	steps := []step{{name: "gofmt", args: []string{"gofmt", "-l", "."}, quiet: true}}
	for _, b := range builds {
		if len(only) > 0 && !slices.Contains(only, b) {
			continue
		}
		// Each run names every variable a build is made of, so that what
		// the shell happens to have set does not change it. The corpus is
		// kept out of these: it would run three times, and under go test's
		// ten minutes.
		env := []string{"GOEXPERIMENT=", "GOFLAGS=", "GOVIDEO_REQUIRE_VECTOR=", "GOVIDEO_TEST_MEDIA=", strict}
		switch b {
		case "simd":
			env[0], env[2] = "GOEXPERIMENT=simd", "GOVIDEO_REQUIRE_VECTOR=1"
		case "purego":
			env[0], env[1] = "GOEXPERIMENT=simd", "GOFLAGS=-tags=purego"
		}
		steps = append(steps,
			step{name: b + ": vet", args: []string{"go", "vet", "./..."}, env: env},
			step{name: b + ": tests", args: []string{"go", "run", "./internal/testreport", "-count=1", "./..."}, env: env})
	}
	if media != "" {
		steps = append(steps, step{
			name: "corpus",
			args: []string{"go", "run", "./internal/testreport", "-count=1", "-run", "TestRealMedia", "-timeout", "30m", "."},
			env:  []string{"GOEXPERIMENT=", "GOFLAGS=", "GOVIDEO_TEST_MEDIA=" + media, strict},
		})
	}
	return steps
}

// environ returns the environment with the step's variables in place of
// those of the same names.
func environ(base, set []string) []string {
	var env []string
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(set, func(s string) bool {
			n, _, _ := strings.Cut(s, "=")
			// Windows does not tell the case of a variable's name.
			return n == name || runtime.GOOS == "windows" && strings.EqualFold(n, name)
		}) {
			env = append(env, kv)
		}
	}
	for _, kv := range set {
		if !strings.HasSuffix(kv, "=") {
			env = append(env, kv)
		}
	}
	return env
}

// run runs a step, with its output on this command's, and says whether it
// passed.
func run(s step, dir string) bool {
	cmd := exec.Command(s.args[0], s.args[1:]...)
	cmd.Dir, cmd.Env = dir, environ(os.Environ(), s.env)
	cmd.Stderr = os.Stderr
	if !s.quiet {
		cmd.Stdout = os.Stdout
		return cmd.Run() == nil
	}
	out, err := cmd.Output()
	os.Stdout.Write(out)
	return err == nil && len(bytes.TrimSpace(out)) == 0
}

// first returns the first line a command prints, or why there is none.
func first(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return name + ": " + err.Error()
	}
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line)
}

func main() {
	lenient := flag.Bool("lenient", false, "let a test skip where the ffmpeg oracle lacks what it needs")
	only := flag.String("only", "", "the builds to run, with commas between: default, simd, purego (all three if not given)")
	flag.Parse()
	var picked []string
	for _, b := range strings.Split(*only, ",") {
		if b = strings.TrimSpace(b); b == "" {
			continue
		}
		if !slices.Contains(builds, b) {
			fmt.Fprintf(os.Stderr, "fulltest: no build %q: there are %s\n", b, strings.Join(builds, ", "))
			os.Exit(2)
		}
		picked = append(picked, b)
	}
	// The steps name packages from the module's root.
	root := first("go", "list", "-m", "-f", "{{.Dir}}")
	if _, err := os.Stat(root); err != nil {
		fmt.Fprintln(os.Stderr, "fulltest: not in a Go module:", root)
		os.Exit(2)
	}

	head := fmt.Sprintf("fulltest on %s/%s, %s, %s", runtime.GOOS, runtime.GOARCH,
		first("go", "version"), first("ffmpeg", "-hide_banner", "-version"))
	fmt.Println(head)
	steps := plan(picked, *lenient, os.Getenv("GOVIDEO_TEST_MEDIA"))
	passed, took := make([]bool, len(steps)), make([]time.Duration, len(steps))
	for i, s := range steps {
		fmt.Printf("\n=== %s: %s %s\n", s.name, strings.Join(nonEmpty(s.env), " "), strings.Join(s.args, " "))
		start := time.Now()
		passed[i] = run(s, root)
		took[i] = time.Since(start).Round(time.Second)
	}

	fmt.Printf("\n%s\n", head)
	failed := 0
	for i, s := range steps {
		mark := "ok"
		if !passed[i] {
			mark = "FAILED"
			failed++
		}
		fmt.Printf("  %-16s %-7s %v\n", s.name, mark, took[i])
	}
	if os.Getenv("GOVIDEO_TEST_MEDIA") == "" {
		fmt.Println("  corpus           not run (GOVIDEO_TEST_MEDIA names no folder of real files)")
	}
	if failed > 0 {
		fmt.Printf("%d of %d steps failed\n", failed, len(steps))
		os.Exit(1)
	}
	fmt.Println("all steps passed")
}

// nonEmpty returns the variables that are given a value.
func nonEmpty(env []string) []string {
	var set []string
	for _, kv := range env {
		if !strings.HasSuffix(kv, "=") {
			set = append(set, kv)
		}
	}
	return set
}
