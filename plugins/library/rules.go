package main

import (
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

// internal tells the files lightness keeps for itself in the folder of a
// workspace: they are never documents.
func internal(name string) bool {
	return slices.Contains(strings.Split(name, "/"), ".lightness")
}

// collection is an object of the server with its values read.
type collection struct {
	ID        string
	Name      string
	Confirmed string
	Rules     []rule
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
		collections = append(collections, collection{ID: object.ID, Name: object.Name, Confirmed: object.Confirmed, Rules: values.Rules})
	}

	return collections, nil
}
