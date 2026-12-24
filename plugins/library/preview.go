package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

// previewRows bounds the files a preview shows, as long as each rule has 5.
const previewRows = 50

// preview says what each rule keeps, from the list of the files alone.
func (l *library) preview(ctx context.Context, job *plugin.JobRun) (plugin.Table, error) {
	d, err := readDeployment(job.Deployment)
	if err != nil {
		return plugin.Table{}, err
	}
	names := map[string]string{}
	for _, location := range job.Locations {
		names[location.ID] = location.Name
	}

	return preview(ctx, job, job.Objects, names, d.converter())
}

func preview(ctx context.Context, server server, objects []plugin.Object, names map[string]string, converter converter) (plugin.Table, error) {
	collections, err := readCollections(objects)
	if err != nil {
		return plugin.Table{}, err
	}
	if len(collections) != 1 {
		return plugin.Table{}, errors.New("a preview is about one collection")
	}

	table := plugin.Table{Columns: []string{"Règle", "Fichier", "Emplacement", "Taille", "Lu"}}
	listed := map[string][]plugin.FileInfo{}
	down := map[string]bool{}
	var lines []string
	left, over := collections[0].Quota, 0
	// fits says of each file whether the quota has room for it. Several rules
	// may keep the same file: it counts once.
	fits := map[string]bool{}

	for i, r := range collections[0].Rules {
		files, ok := listed[r.Location]
		if !ok {
			files, err = server.List(ctx, r.Location, patternsOf(r.Location, collections[0].Rules)...)
			if down[r.Location] = errors.Is(err, plugin.ErrLocationUnavailable); err != nil && !down[r.Location] {
				return plugin.Table{}, err
			}
			listed[r.Location] = files
		}
		if down[r.Location] {
			lines = append(lines, fmt.Sprintf("Règle %d : l'emplacement ne répond pas.", i+1))
			continue
		}

		kept, unread, beyond := 0, 0, 0
		var bytes int64
		formatsUnread := map[string]int{}
		for _, file := range files {
			if !r.keep(r.Location, file.Name) {
				continue
			}

			read := "oui"
			switch {
			case !converter.supports(file.Name):
				unread++
				formatsUnread[extension(file.Name)]++
				read = "non, format non lu"
			case file.Size > maxFileBytes:
				unread++
				read = "non, trop gros"
			default:
				id := documentID(r.Location, file.Name)
				if _, seen := fits[id]; !seen {
					if fits[id] = collections[0].Group == "" || left.room(file.Size); !fits[id] {
						over++
					}
				}
				if fits[id] {
					kept++
					bytes += file.Size
				} else {
					beyond++
					read = "non, au-delà de la limite"
				}
			}
			// Each rule shows its share.
			if kept+unread+beyond <= max(previewRows/len(collections[0].Rules), 5) {
				table.Rows = append(table.Rows, []string{itoa(i + 1), file.Name, names[r.Location], size(file.Size), read})
			}
		}

		line := fmt.Sprintf("Règle %d : %s à indexer (%s)", i+1, plural(kept, "fichier"), size(bytes))
		if unread > 0 {
			line += fmt.Sprintf(", %d non lus", unread)
		}
		line += "."
		if len(formatsUnread) > 0 {
			line += " Formats non lus : " + formats(formatsUnread) + "."
		}
		lines = append(lines, line)
	}
	if over > 0 {
		lines = append(lines, fmt.Sprintf("La limite de vos collections laisse de côté %s, sans compter ce que contiennent les autres.", plural(over, "fichier")))
	}
	table.Message = strings.Join(lines, " ")

	return table, nil
}

func plural(n int, word string) string {
	if n > 1 {
		word += "s"
	}

	return itoa(n) + " " + word
}

func size(bytes int64) string {
	switch {
	case bytes < 1<<10:
		return fmt.Sprintf("%d o", bytes)
	case bytes < 1<<20:
		return strings.Replace(fmt.Sprintf("%.1f Kio", float64(bytes)/(1<<10)), ".", ",", 1)
	default:
		return strings.Replace(fmt.Sprintf("%.1f Mio", float64(bytes)/(1<<20)), ".", ",", 1)
	}
}
