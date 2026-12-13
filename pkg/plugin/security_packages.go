package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Loaded packages: which of an image's packages the service's processes actually load. An
// image scan lists every package in the image, dev tools and unused transitive dependencies
// included; a CVE in a package no process loads is far less urgent. The Node instrumentation
// (observe) logs the packages it has loaded a minute after start and then every hour:
//
//	{"message":"Loaded packages","event":"loaded_packages","batch":1765412345678,"part":1,"parts":8,
//	 "total":742,"packages":["@nestjs/core@11.1.3","express@4.21.0",...]}
//
// at most 100 per line, one batch id per report. The newest complete report of each pod in the
// last packagesReach is read from the service's container logs.

const (
	loadedPackagesEvent = "loaded_packages"
	// packagesReach is how far back the reports are looked for: an hour between reports, plus
	// a margin for a slow scrape of the log line.
	packagesReach = 75 * time.Minute
	// packagesLines caps the lines read (about 8 per pod per report).
	packagesLines = 1000
)

// LoadedPackages says what the service's processes reported loading.
type LoadedPackages struct {
	// Count is the distinct name@version entries across the pods' newest reports.
	Count int `json:"count"`
	// Pods is how many processes reported.
	Pods int `json:"pods"`
	// At is the newest report (unix ms).
	At int64 `json:"at"`
}

// packagesSelector is the LogQL for a service's package reports: its container's logs. Pure.
func packagesSelector(nsLabel, containerLabel, namespace, service, cluster string) string {
	sel := matchers(fmt.Sprintf(`%s=%q`, nsLabel, namespace), fmt.Sprintf(`%s=%q`, containerLabel, service), cluster)
	return "{" + sel + "} |= `\"" + loadedPackagesEvent + "\"`"
}

// readLoadedPackages reads the pods' newest package reports in the reach before `to`. The set
// is nil when no process reported.
func (a *App) readLoadedPackages(ctx context.Context, l *lokiSource, namespace, service, cluster string, to time.Time) (map[string]bool, *LoadedPackages, error) {
	ctx, cancel := context.WithTimeout(ctx, securityTimeout)
	defer cancel()
	body, err := l.get(ctx, "/loki/api/v1/query_range", url.Values{
		"query": {packagesSelector(a.otelCfg.Runtime.Labels.Namespace, a.otelCfg.Runtime.Container.ContainerLabel,
			namespace, service, cluster)},
		"start":     {strconv.FormatInt(to.Add(-packagesReach).UnixNano(), 10)},
		"end":       {strconv.FormatInt(to.UnixNano(), 10)},
		"limit":     {strconv.Itoa(packagesLines)},
		"direction": {"backward"},
	})
	if err != nil {
		return nil, nil, err
	}
	streams, err := parseLokiStreams(body)
	if err != nil {
		return nil, nil, err
	}
	set, info := foldPackageReports(streams)
	return set, info, nil
}

// packageReport is one log line of a report.
type packageReport struct {
	Event    string   `json:"event"`
	Batch    int64    `json:"batch"`
	Part     int      `json:"part"`
	Parts    int      `json:"parts"`
	Packages []string `json:"packages"`
}

// foldPackageReports keeps each stream's (pod's) newest batch and joins the pods' packages.
// Pure.
func foldPackageReports(streams []lokiStream) (map[string]bool, *LoadedPackages) {
	type batch struct {
		id       int64
		packages []string
	}
	newest := map[string]*batch{}
	for _, s := range streams {
		key := streamKey(s.Stream)
		for _, v := range s.Values {
			var r packageReport
			if json.Unmarshal([]byte(v[1]), &r) != nil || r.Event != loadedPackagesEvent || r.Batch == 0 {
				continue
			}
			b := newest[key]
			switch {
			case b == nil || r.Batch > b.id:
				newest[key] = &batch{id: r.Batch, packages: append([]string(nil), r.Packages...)}
			case r.Batch == b.id:
				b.packages = append(b.packages, r.Packages...)
			}
		}
	}
	if len(newest) == 0 {
		return nil, nil
	}
	set := map[string]bool{}
	info := &LoadedPackages{Pods: len(newest)}
	for _, b := range newest {
		for _, p := range b.packages {
			set[p] = true
		}
		if b.id > info.At {
			info.At = b.id
		}
	}
	info.Count = len(set)
	return set, info
}

// streamKey identifies a stream by its labels. Pure.
func streamKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(',')
	}
	return b.String()
}

// runtimePackageTypes are Trivy's package types of an application's own dependencies, which a
// process's loaded-packages report (name@version) names. An OS package's type is the image's
// distribution (debian, alpine, ubuntu, ...): no runtime reports those.
var runtimePackageTypes = map[string]bool{
	"node-pkg": true, "npm": true, "yarn": true, "pnpm": true, "bun": true,
	"python-pkg": true, "pip": true, "pipenv": true, "poetry": true, "uv": true, "conda-pkg": true,
	"jar": true, "pom": true, "gradle": true, "sbt": true,
	"gobinary": true, "gomod": true,
	"gemspec": true, "bundler": true,
	"cargo": true, "rustbinary": true, "rust-binary": true,
	"composer": true, "composer-vendor": true,
	"nuget": true, "dotnet-core": true, "packages-props": true,
	"conan": true, "cocoapods": true, "swift": true, "pub": true, "hex": true, "julia": true,
}

// markLoaded says for each CVE whether its package at the installed version is loaded. Only a
// CVE in a package a report can name is marked: an OS package is never in a report, so its
// CVEs stay unmarked rather than read "not loaded". A CVE with a package type is marked when
// the type is an application dependency's. Without one (trivy-operator exports no
// package_type label by default) the type can't tell a Debian libxml2 from an npm package, so
// such a CVE is marked only when the report names its package at some version: the report
// then speaks for that package. Pure apart from writing cves[i].Loaded.
func markLoaded(cves []SecurityCVE, loaded map[string]bool) {
	if loaded == nil {
		return
	}
	var names map[string]bool
	for i := range cves {
		if t := strings.ToLower(cves[i].PackageType); t != "" {
			if !runtimePackageTypes[t] {
				continue
			}
		} else {
			if names == nil {
				names = loadedNames(loaded)
			}
			if !names[cves[i].Package] {
				continue
			}
		}
		v := loaded[cves[i].Package+"@"+cves[i].Installed]
		cves[i].Loaded = &v
	}
}

// loadedNames is the package names of a loaded set's name@version entries. A scoped npm name
// starts with "@", so the version follows the last "@" past the first character. Pure.
func loadedNames(loaded map[string]bool) map[string]bool {
	names := make(map[string]bool, len(loaded))
	for p := range loaded {
		if i := strings.LastIndex(p, "@"); i > 0 {
			p = p[:i]
		}
		names[p] = true
	}
	return names
}
