package plugin

import (
	"strconv"
	"testing"
)

func TestPackagesSelector(t *testing.T) {
	got := packagesSelector("namespace", "container", "shop", "api", `cluster="eu"`)
	want := `{namespace="shop", container="api", cluster="eu"} |= ` + "`\"loaded_packages\"`"
	if got != want {
		t.Errorf("selector = %s\nwant %s", got, want)
	}
}

func TestFoldPackageReports(t *testing.T) {
	line := func(batch int64, part, parts int, pkgs ...string) [2]string {
		b := `{"message":"Loaded packages","event":"loaded_packages","batch":` + i64s(batch) + `,"part":` + i64s(int64(part)) +
			`,"parts":` + i64s(int64(parts)) + `,"packages":[`
		for i, p := range pkgs {
			if i > 0 {
				b += ","
			}
			b += `"` + p + `"`
		}
		return [2]string{"0", b + `]}`}
	}
	streams := []lokiStream{
		{Stream: map[string]string{"pod": "api-1"}, Values: [][2]string{
			line(200, 2, 2, "undici@6.28.0"),
			line(200, 1, 2, "express@4.21.0"),
			line(100, 1, 1, "old@1.0.0"),
			{"0", `{"message":"something else"}`},
			{"0", "not json"},
		}},
		{Stream: map[string]string{"pod": "api-2"}, Values: [][2]string{line(150, 1, 1, "express@4.21.0", "lodash@4.17.21")}},
	}
	set, info := foldPackageReports(streams)
	if info == nil || info.Pods != 2 || info.Count != 3 || info.At != 200 {
		t.Fatalf("info = %+v", info)
	}
	for _, p := range []string{"express@4.21.0", "undici@6.28.0", "lodash@4.17.21"} {
		if !set[p] {
			t.Errorf("%s should be loaded", p)
		}
	}
	if set["old@1.0.0"] {
		t.Error("an older report of the same pod is not used")
	}
	if s, i := foldPackageReports(nil); s != nil || i != nil {
		t.Error("no reports: unknown, not empty")
	}

	unknown := []SecurityCVE{{Package: "tar", Installed: "7.5.22"}}
	markLoaded(unknown, nil)
	if unknown[0].Loaded != nil {
		t.Error("without reports a CVE's state stays unknown")
	}
}

func TestMarkLoaded(t *testing.T) {
	set := map[string]bool{"undici@6.28.0": true, "express@4.21.0": true, "@nestjs/core@11.1.3": true, "lodash@4.17.21": true}
	state := func(c SecurityCVE) string {
		switch {
		case c.Loaded == nil:
			return "unmarked"
		case *c.Loaded:
			return "loaded"
		}
		return "not loaded"
	}

	// Real trivy-operator series carry no package_type: the report decides which CVEs it
	// speaks for, by naming the package at some version.
	cves := []SecurityCVE{
		{Package: "undici", Installed: "6.28.0"},
		{Package: "undici", Installed: "7.0.0"},
		{Package: "@nestjs/core", Installed: "11.1.3"},
		{Package: "@nestjs/core", Installed: "10.4.0"},
		{Package: "libxml2", Installed: "2.9.14+dfsg-1.3~deb13u3"},
		{Package: "libc6", Installed: "2.36-9+deb12u10"},
		{Package: "tar", Installed: "7.5.22"},
	}
	markLoaded(cves, set)
	for i, want := range []string{"loaded", "not loaded", "loaded", "not loaded", "unmarked", "unmarked", "unmarked"} {
		if got := state(cves[i]); got != want {
			t.Errorf("%s@%s: %s, want %s", cves[i].Package, cves[i].Installed, got, want)
		}
	}

	// With a package type, an application dependency is marked whether or not the report names
	// it, and an OS package never is.
	typed := []SecurityCVE{
		{Package: "undici", PackageType: "node-pkg", Installed: "6.28.0"},
		{Package: "tar", PackageType: "node-pkg", Installed: "7.5.22"},
		{Package: "libc6", PackageType: "debian", Installed: "2.36-9"},
		{Package: "musl", PackageType: "alpine", Installed: "1.2.5-r0"},
	}
	markLoaded(typed, set)
	for i, want := range []string{"loaded", "not loaded", "unmarked", "unmarked"} {
		if got := state(typed[i]); got != want {
			t.Errorf("%s (%s): %s, want %s", typed[i].Package, typed[i].PackageType, got, want)
		}
	}
}

func i64s(v int64) string { return strconv.FormatInt(v, 10) }
