package main

import (
	"slices"
	"strings"
	"testing"
)

// names returns the steps' names, for comparing.
func names(steps []step) string {
	var n []string
	for _, s := range steps {
		n = append(n, s.name)
	}
	return strings.Join(n, ", ")
}

func TestPlan(t *testing.T) {
	all := plan(nil, false, "")
	if got, want := names(all), "gofmt, default: vet, default: tests, simd: vet, simd: tests, purego: vet, purego: tests"; got != want {
		t.Errorf("steps %q, want %q", got, want)
	}
	// What makes each build the build it is called.
	for _, c := range []struct{ step, has, hasNot string }{
		{"default: tests", "GOEXPERIMENT=", "GOEXPERIMENT=simd"},
		{"default: tests", "GOVIDEO_ORACLE_STRICT=1", "GOFLAGS=-tags=purego"},
		{"simd: tests", "GOEXPERIMENT=simd", "GOFLAGS=-tags=purego"},
		{"simd: tests", "GOVIDEO_REQUIRE_VECTOR=1", "GOVIDEO_ORACLE_STRICT="},
		{"simd: vet", "GOEXPERIMENT=simd", "GOFLAGS=-tags=purego"},
		{"purego: tests", "GOEXPERIMENT=simd", "GOVIDEO_REQUIRE_VECTOR=1"},
		{"purego: tests", "GOFLAGS=-tags=purego", "GOEXPERIMENT="},
		// The corpus runs once, as a step of its own.
		{"default: tests", "GOVIDEO_TEST_MEDIA=", "GOVIDEO_TEST_MEDIA=/media"},
	} {
		i := slices.IndexFunc(all, func(s step) bool { return s.name == c.step })
		if i < 0 {
			t.Fatalf("no step %q", c.step)
		}
		if env := all[i].env; !slices.Contains(env, c.has) || slices.Contains(env, c.hasNot) {
			t.Errorf("%s: environment %q, want %q and not %q", c.step, env, c.has, c.hasNot)
		}
	}

	// Nothing is passed from go test's cache.
	for _, s := range all {
		if strings.HasSuffix(s.name, ": tests") && !slices.Contains(s.args, "-count=1") {
			t.Errorf("%s: %q may be answered from the cache", s.name, s.args)
		}
	}

	some := plan([]string{"simd"}, true, "/media")
	if got, want := names(some), "gofmt, simd: vet, simd: tests, corpus"; got != want {
		t.Errorf("steps %q, want %q", got, want)
	}
	if env := some[2].env; !slices.Contains(env, "GOVIDEO_ORACLE_STRICT=") {
		t.Errorf("lenient: environment %q leaves the oracle strict", env)
	}
	corpus := some[3]
	if !slices.Contains(corpus.env, "GOVIDEO_TEST_MEDIA=/media") || !slices.Contains(corpus.args, "TestRealMedia") || !slices.Contains(corpus.args, "-count=1") {
		t.Errorf("corpus: %q with %q", corpus.args, corpus.env)
	}
}

func TestEnviron(t *testing.T) {
	got := environ([]string{"PATH=/bin", "GOFLAGS=-count=1", "GOEXPERIMENT=old", "HOME=/h"},
		[]string{"GOEXPERIMENT=simd", "GOFLAGS=", "GOVIDEO_ORACLE_STRICT=1"})
	want := []string{"PATH=/bin", "HOME=/h", "GOEXPERIMENT=simd", "GOVIDEO_ORACLE_STRICT=1"}
	if !slices.Equal(got, want) {
		t.Errorf("environment %q, want %q", got, want)
	}
}
