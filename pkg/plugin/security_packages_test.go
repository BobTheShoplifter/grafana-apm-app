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

	cves := []SecurityCVE{{Package: "undici", Installed: "6.28.0"}, {Package: "undici", Installed: "7.0.0"}, {Package: "tar", Installed: "7.5.22"}}
	markLoaded(cves, set)
	if cves[0].Loaded == nil || !*cves[0].Loaded || *cves[1].Loaded || *cves[2].Loaded {
		t.Errorf("marks = %v %v %v", *cves[0].Loaded, *cves[1].Loaded, *cves[2].Loaded)
	}
	unknown := []SecurityCVE{{Package: "tar", Installed: "7.5.22"}}
	markLoaded(unknown, nil)
	if unknown[0].Loaded != nil {
		t.Error("without reports a CVE's state stays unknown")
	}
	// The report names npm packages: an OS package's CVE is neither loaded nor "not loaded".
	typed := []SecurityCVE{{Package: "undici", PackageType: "node-pkg", Installed: "6.28.0"}, {Package: "libc6", PackageType: "debian", Installed: "2.36-9"},
		{Package: "musl", PackageType: "alpine", Installed: "1.2.5-r0"}}
	markLoaded(typed, set)
	if typed[0].Loaded == nil || !*typed[0].Loaded || typed[1].Loaded != nil || typed[2].Loaded != nil {
		t.Errorf("typed marks = %v %v %v", typed[0].Loaded, typed[1].Loaded, typed[2].Loaded)
	}
}

func i64s(v int64) string { return strconv.FormatInt(v, 10) }
