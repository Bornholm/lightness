package main

import (
	"path"
	"slices"
	"strings"

	"github.com/bornholm/lightness/sdk/plugin"
)

// rule keeps the files of one location that a pattern includes and none
// excludes.
type rule struct {
	Location string   `json:"location"`
	Include  []string `json:"include"`
	Exclude  []string `json:"exclude"`
}

func (r rule) keep(location, name string) bool {
	if r.Location != location || internal(name) {
		return false
	}
	match := func(pattern string) bool { return plugin.MatchPath(pattern, name) }

	return slices.ContainsFunc(r.Include, match) && !slices.ContainsFunc(r.Exclude, match)
}

// patternsOf returns what to ask of the server for a location: the files its
// rules may keep. None asks for every file.
func patternsOf(location string, rules []rule) []string {
	var patterns []string
	for _, r := range rules {
		if r.Location == location {
			patterns = append(patterns, r.Include...)
		}
	}
	slices.Sort(patterns)
	patterns = slices.Compact(patterns)

	if len(patterns) > plugin.MaxListPatterns || slices.Contains(patterns, "**") {
		return nil
	}

	return patterns
}

// internal tells the files lightness keeps for itself in the folder of a
// workspace, and the ones Word and LibreOffice leave next to an open document:
// they are never documents.
func internal(name string) bool {
	base := path.Base(name)

	return strings.HasPrefix(base, "~$") || strings.HasPrefix(base, ".~lock.") || slices.Contains(strings.Split(name, "/"), ".lightness")
}

// collection is an object of the server with its values read.
type collection struct {
	ID        string
	Name      string
	Confirmed string
	Rules     []rule
	// Group is the person a personal collection belongs to, empty for the
	// instance, and Quota what they may have indexed.
	Group string
	Quota quota
}

// quota bounds the documents of one person, all their collections together.
type quota struct {
	Files int64 `json:"personal_files"`
	Bytes int64 `json:"personal_bytes"`
}

// room takes a file from what is left of the quota. It returns false when the
// file does not fit.
func (q *quota) room(size int64) bool {
	if q.Files < 1 || q.Bytes < size {
		return false
	}
	q.Files--
	q.Bytes -= size

	return true
}

func (c collection) keep(location, name string) bool {
	return slices.ContainsFunc(c.Rules, func(r rule) bool { return r.keep(location, name) })
}

func readCollections(objects []plugin.Object) ([]collection, error) {
	collections := make([]collection, 0, len(objects))
	for _, object := range objects {
		var values struct {
			Rules []rule `json:"rules"`
		}
		if err := object.Bind(&values); err != nil {
			return nil, err
		}
		c := collection{ID: object.ID, Name: object.Name, Confirmed: object.Confirmed, Rules: values.Rules, Group: object.Group}
		if err := object.BindSettings(&c.Quota); err != nil {
			return nil, err
		}
		collections = append(collections, c)
	}

	return collections, nil
}
