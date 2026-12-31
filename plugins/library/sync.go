package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bornholm/amoxtli"
	"github.com/bornholm/lightness/sdk/plugin"
	"github.com/pkg/errors"
)

const (
	// minRemoved files at least, and half of a collection, gone at once wait
	// for a confirmation: the location may be half there.
	minRemoved = 5
	// reportEvery is how often the pages learn where a long run is.
	reportEvery = 5 * time.Second
	// maxStarts is how many times the plugin starts on a document that stops
	// it, before it leaves the document out.
	maxStarts = 2
	// maxFaults in a row are not the fault of the documents: they stop the run
	// when the engine makes them, and leave the location when it does.
	maxFaults = 3
)

// server is what a run asks lightness. A *plugin.JobRun is one.
type server interface {
	List(ctx context.Context, locationID string, patterns ...string) ([]plugin.FileInfo, error)
	Open(ctx context.Context, locationID, name string) (io.ReadCloser, error)
	Report(objectID string, report plugin.Report) error
	Progress(message string) error
}

func (l *library) run(ctx context.Context, job *plugin.JobRun) error {
	d, err := readDeployment(job.Deployment)
	if err != nil {
		return err
	}

	return l.sync(ctx, job, job.Objects, d)
}

// sync brings the index to what the collections ask and the locations hold.
func (l *library) sync(ctx context.Context, server server, objects []plugin.Object, d deployment) error {
	collections, err := readCollections(objects)
	if err != nil {
		return err
	}
	x, err := l.index(ctx, d)
	if err != nil {
		return err
	}
	known, err := x.catalog.documents()
	if err != nil {
		return err
	}

	s := &syncer{
		index: x, server: server, converter: l.reader(d), collections: collections, known: known,
		wanted: map[string]document{}, down: map[string]bool{}, held: map[string]*plugin.Confirmation{},
		unread: map[string]map[string]int{}, over: map[string]int{}, pending: map[string]bool{},
		stale: map[string]bool{}, silent: map[string]int{},
	}

	s.converter.alive = s.alive

	return s.run(ctx)
}

type syncer struct {
	index       *index
	server      server
	converter   converter
	collections []collection
	// known are the documents of the catalog, by identifier.
	known map[string]document
	// wanted are the documents the collections ask for, as the locations
	// show them.
	wanted map[string]document
	// down are the locations that do not answer.
	down map[string]bool
	// held are the removals that wait for somebody, by collection, and unread
	// counts the files of a format the plugin does not read, by extension.
	held   map[string]*plugin.Confirmation
	unread map[string]map[string]int
	// over counts the documents past the quota of a person, by collection.
	over map[string]int
	// pending are the documents this run has yet to index.
	pending map[string]bool
	// stale are the documents that changed and could not be read again: their
	// former version stays.
	stale map[string]bool
	// engineIDs are the collections of the engine, by object.
	engineIDs map[string]string

	reported time.Time
	faults   int
	// silent counts, by location, the files in a row that could not be read.
	silent map[string]int
}

func (s *syncer) run(ctx context.Context) error {
	if err := s.look(ctx); err != nil {
		return err
	}
	if err := s.prepareCollections(ctx); err != nil {
		return err
	}
	if err := s.removeAndMove(ctx); err != nil {
		return err
	}
	if err := s.dropCollections(ctx); err != nil {
		return err
	}
	if err := s.report(); err != nil {
		return err
	}
	if err := s.indexAll(ctx); err != nil {
		return err
	}

	return s.report()
}

// look lists the locations and decides which documents the collections want.
func (s *syncer) look(ctx context.Context) error {
	locations := map[string]bool{}
	var rules []rule
	for _, c := range s.collections {
		rules = append(rules, c.Rules...)
		for _, r := range c.Rules {
			locations[r.Location] = true
		}
	}

	present := map[string]bool{}
	for _, location := range slices.Sorted(maps.Keys(locations)) {
		files, err := s.server.List(ctx, location, patternsOf(location, rules)...)
		if errors.Is(err, plugin.ErrLocationUnavailable) {
			s.down[location] = true
			continue
		}
		if err != nil {
			return errors.WithStack(err)
		}

		for _, file := range files {
			present[documentID(location, file.Name)] = true
			s.want(document{Location: location, Name: file.Name, Size: file.Size, Tag: file.Tag})
		}
	}

	// Nothing says that the files of a location that does not answer are
	// gone. The rules still apply to the ones already known.
	for id, d := range s.known {
		if s.down[d.Location] {
			present[id] = true
			s.want(d)
		}
	}

	s.hold(present)
	s.applyQuotas()

	return nil
}

func (s *syncer) want(d document) {
	d.Collections = nil
	for _, c := range s.collections {
		if !c.keep(d.Location, d.Name) {
			continue
		}
		if !s.converter.supports(d.Name) {
			if s.unread[c.ID] == nil {
				s.unread[c.ID] = map[string]int{}
			}
			s.unread[c.ID][extension(d.Name)]++
			continue
		}
		d.Collections = append(d.Collections, c.ID)
	}
	if len(d.Collections) > 0 {
		slices.Sort(d.Collections)
		s.wanted[d.id()] = d
	}
}

// hold keeps the documents whose files are gone, when too many went at once
// and nobody accepted it.
func (s *syncer) hold(present map[string]bool) {
	for _, c := range s.collections {
		var gone []string
		total := 0
		for id, d := range s.known {
			if !d.indexed() || !slices.Contains(d.Collections, c.ID) || !c.keep(d.Location, d.Name) {
				continue
			}
			total++
			if !present[id] {
				gone = append(gone, id)
			}
		}
		if len(gone) < minRemoved || 2*len(gone) < total {
			continue
		}

		slices.Sort(gone)
		sum := sha256.Sum256([]byte(strings.Join(gone, "\n")))
		key := hex.EncodeToString(sum[:16])
		if c.Confirmed == key {
			continue
		}

		s.held[c.ID] = &plugin.Confirmation{Key: key, Message: fmt.Sprintf(
			"%d documents sur %d ont disparu de leur emplacement. Ils restent dans la collection tant que vous n'avez pas confirmé leur retrait.", len(gone), total)}
		for _, id := range gone {
			d, ok := s.wanted[id]
			if !ok {
				d = s.known[id]
				d.Collections = nil
			}
			d.Collections = append(slices.Clone(d.Collections), c.ID)
			slices.Sort(d.Collections)
			s.wanted[id] = d
		}
	}
}

// applyQuotas leaves out the documents past what each person may have. The ones
// indexed already come first: a new file never takes the place of another.
func (s *syncer) applyQuotas() {
	left := map[string]*quota{}
	groups := map[string]string{}
	for _, c := range s.collections {
		if c.Group != "" {
			left[c.Group], groups[c.ID] = &c.Quota, c.Group
		}
	}
	if len(left) == 0 {
		return
	}

	indexed := func(id string) bool { d, ok := s.known[id]; return ok && d.indexed() }
	order := slices.SortedFunc(maps.Keys(s.wanted), func(a, b string) int {
		if x, y := indexed(a), indexed(b); x != y {
			if x {
				return -1
			}

			return 1
		}
		x, y := s.wanted[a], s.wanted[b]

		return cmp.Or(cmp.Compare(x.Location, y.Location), cmp.Compare(x.Name, y.Name))
	})

	for _, id := range order {
		d := s.wanted[id]
		// The locations of a person serve their collections alone.
		group := ""
		for _, c := range d.Collections {
			group = cmp.Or(group, groups[c])
		}
		if group == "" || left[group].room(d.Size) {
			continue
		}

		for _, c := range d.Collections {
			s.over[c]++
		}
		delete(s.wanted, id)
	}
}

func (s *syncer) prepareCollections(ctx context.Context) error {
	ids, err := s.index.catalog.collections()
	if err != nil {
		return err
	}
	s.engineIDs = ids

	for _, c := range s.collections {
		if ids[c.ID] != "" {
			continue
		}
		id, err := s.index.engine.createCollection(ctx, c.ID)
		if err != nil {
			return err
		}
		if err := s.index.catalog.saveCollection(c.ID, id); err != nil {
			return err
		}
		ids[c.ID] = id
	}

	return nil
}

func (s *syncer) engineCollections(objects []string) []string {
	ids := make([]string, len(objects))
	for i, object := range objects {
		ids[i] = s.engineIDs[object]
	}

	return ids
}

// alive tells the server that the run goes on, during work that asks it
// nothing.
func (s *syncer) alive() { _ = s.server.Progress("") }

// removeAndMove applies what needs no file: documents that no collection wants
// any more, and documents that change collections.
func (s *syncer) removeAndMove(ctx context.Context) error {
	for _, id := range slices.Sorted(maps.Keys(s.known)) {
		before := s.known[id]
		wanted, ok := s.wanted[id]

		switch {
		case !ok:
			if err := s.index.engine.remove(ctx, id); err != nil {
				return err
			}
			if err := s.index.catalog.forget(id); err != nil {
				return err
			}
			delete(s.known, id)
			s.alive()

		case !slices.Equal(before.Collections, wanted.Collections):
			if before.indexed() {
				unfinished := before.Retry
				if err := s.unfinished(before, true); err != nil {
					return err
				}
				err := s.index.engine.move(ctx, id, s.engineCollections(wanted.Collections), s.alive)
				if err != nil && !errors.Is(err, amoxtli.ErrNotFound) {
					return err
				}
				// A stop had cut this document short: it is read again.
				if err != nil || unfinished {
					before.Hash, before.Retry = "", true
				}
			}
			before.Collections = wanted.Collections
			if err := s.index.catalog.save(before); err != nil {
				return err
			}
			s.known[id] = before
		}
	}

	return nil
}

// unfinished notes that the engine is about to replace a document. If the
// plugin stops before the end, the next run indexes it again.
func (s *syncer) unfinished(d document, known bool) error {
	d.Hash, d.Retry = "", true
	if !known {
		d.Fault = "indexation interrompue"
	}

	return s.index.catalog.save(d)
}

// dropCollections forgets the collections that are gone. No document is in
// them any more.
func (s *syncer) dropCollections(ctx context.Context) error {
	for object, id := range maps.Clone(s.engineIDs) {
		if slices.ContainsFunc(s.collections, func(c collection) bool { return c.ID == object }) {
			continue
		}
		if err := s.index.engine.deleteCollection(ctx, id); err != nil {
			return err
		}
		if err := s.index.catalog.forgetCollection(object); err != nil {
			return err
		}
		delete(s.engineIDs, object)
	}

	return nil
}

// faultStops is the fault of a document that stopped the plugin.
const faultStops = unreadable("document trop lourd à lire")

// readerVersion changes when amoxtli gives another text for the same file: the
// ones it reads are then read again, without the PDFs, which take long.
const readerVersion = 1

// indexAll indexes the new and changed documents, one of each location in
// turn: a large location does not hold the others back.
func (s *syncer) indexAll(ctx context.Context) error {
	queues := map[string][]document{}
	for id, d := range s.wanted {
		before, ok := s.known[id]
		unchanged := ok && !before.Retry && before.Size == d.Size && before.Tag == d.Tag &&
			(s.converter.scans == nil || before.Scans || extension(d.Name) != ".pdf") &&
			(before.Reader == readerVersion || !readByAmoxtli(d.Name))
		if unchanged || s.down[d.Location] {
			continue
		}
		queues[d.Location] = append(queues[d.Location], d)
		s.pending[id] = true
	}
	for _, queue := range queues {
		slices.SortFunc(queue, func(a, b document) int { return cmp.Compare(a.Name, b.Name) })
	}
	if len(s.pending) > 0 {
		if err := s.report(); err != nil {
			return err
		}
	}

	for len(queues) > 0 {
		for _, location := range slices.Sorted(maps.Keys(queues)) {
			d := queues[location][0]
			if queues[location] = queues[location][1:]; len(queues[location]) == 0 {
				delete(queues, location)
			}

			err := s.indexOne(ctx, d)
			if errors.Is(err, plugin.ErrLocationUnavailable) {
				// One file may be closed to the server, several in a row are
				// the location. The next run takes the rest.
				if s.silent[location]++; s.silent[location] >= maxFaults {
					s.down[location] = true
					delete(queues, location)
				}
				err = s.closed(d)
			} else {
				s.silent[location] = 0
			}
			if err != nil {
				return err
			}
			delete(s.pending, d.id())

			if time.Since(s.reported) >= reportEvery {
				if err := s.report(); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// closed notes a file the server could not read. What was indexed of it stays.
func (s *syncer) closed(d document) error {
	id := d.id()
	if before, ok := s.known[id]; ok && before.indexed() {
		s.stale[id] = true

		return nil
	}

	d.Hash, d.Fault, d.Retry = "", "fichier inaccessible", true
	s.known[id] = d

	return s.index.catalog.save(d)
}

func (s *syncer) indexOne(ctx context.Context, d document) (err error) {
	id := d.id()
	// A document that stops the plugin, for its memory or its time, would do
	// so at every run, and hold back all the others.
	starts, err := s.index.catalog.begin(d)
	if err != nil {
		return err
	}
	start, done := d, false
	defer func() {
		var endErr error
		if done && err == nil {
			endErr = s.index.catalog.end(id)
		} else {
			endErr = s.index.catalog.cancel(start, starts)
		}
		if err == nil {
			err = endErr
		}
	}()

	before, known := s.known[id]
	// Scans holds for a document left out too: without it, a PDF would come back
	// at every run.
	d.Hash, d.Fault, d.Retry, d.Scans = "", "", false, s.converter.scans != nil
	if readByAmoxtli(d.Name) {
		d.Reader = readerVersion
	}

	var (
		text, hash string
		left       leftOut
	)
	if starts > maxStarts {
		slog.Warn("a document stopped the plugin several times", slog.String("location", d.Location), slog.String("name", d.Name))
		err = faultStops
	} else {
		text, hash, left, err = s.fetch(ctx, d)
	}
	d.Unread, d.Short = left.pages, left.short
	same := known && before.Scans && before.Size == d.Size && before.Tag == d.Tag
	if left.late {
		d.Late = 1
		if same {
			d.Late = before.Late + 1
		}
		d.Retry = d.Late < maxLate
	}
	var fault unreadable
	unread := errors.As(err, &fault)

	switch {
	case left.late && same && before.indexed() && before.Hash != "" && (unread || left.pages >= before.Unread):
		// This run did no better than the one before: its text stays.
		d.Hash, d.Unread, d.Short = before.Hash, before.Unread, before.Short

	case starts > maxStarts && known && before.Size == d.Size && before.Tag == d.Tag && before.indexed() && before.Hash != "":
		// The text read before the OCR was there stays too. The text of an
		// earlier version of the file goes, as for any version it cannot read.
		d.Hash, d.Unread, d.Short = before.Hash, before.Unread, before.Short

	case errors.Is(err, plugin.ErrFileNotFound):
		// Removed since the list: the next run sees it.
		return nil

	case errors.Is(err, plugin.ErrFileRefused):
		return s.closed(d)

	case unread:
		if known {
			if err := s.unfinished(before, true); err != nil {
				return err
			}
		}
		if err := s.index.engine.remove(ctx, id); err != nil {
			return err
		}
		d.Fault = string(fault)

	case err != nil:
		return err

	case known && before.indexed() && before.Hash == hash:
		// The same content under a new tag.
		d.Hash = hash

	default:
		unfinished := d
		if known {
			unfinished = before
		}
		if err := s.unfinished(unfinished, known && before.indexed()); err != nil {
			return err
		}

		d.Hash = hash
		if err := s.index.engine.index(ctx, id, text, s.engineCollections(d.Collections), s.alive); err != nil {
			if ctx.Err() != nil {
				return errors.WithStack(ctx.Err())
			}
			if s.faults++; s.faults >= maxFaults {
				return err
			}
			warn("a document was not indexed", err)
			d.Hash, d.Fault, d.Retry = "", "erreur du moteur", true
		} else {
			s.faults = 0
		}
	}

	s.known[id] = d
	// The earlier stops of a document to leave out, or to try again, still count.
	done = starts <= maxStarts && !d.Retry

	return s.index.catalog.save(d)
}

// fetch reads a document and turns it into Markdown.
func (s *syncer) fetch(ctx context.Context, d document) (text, hash string, left leftOut, err error) {
	if d.Size > maxFileBytes {
		return "", "", leftOut{}, unreadable("fichier trop gros")
	}

	file, err := s.server.Open(ctx, d.Location, d.Name)
	if err != nil {
		return "", "", leftOut{}, err
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return "", "", leftOut{}, err
	}
	if len(data) > maxFileBytes {
		return "", "", leftOut{}, unreadable("fichier trop gros")
	}

	converter := s.converter
	converter.left = &left
	if text, err = converter.markdown(ctx, d.Name, data); err != nil {
		return "", "", left, err
	}
	sum := sha256.Sum256([]byte(text))

	return text, hex.EncodeToString(sum[:]), left, nil
}

// report says where each collection stands.
func (s *syncer) report() error {
	s.reported = time.Now()

	for _, c := range s.collections {
		var indexed, bytes, faults, pending, stale, pages, short int64
		reasons := map[string]int{}
		for id, wanted := range s.wanted {
			if !slices.Contains(wanted.Collections, c.ID) {
				continue
			}
			switch d, ok := s.known[id]; {
			case ok && d.indexed():
				indexed++
				bytes += d.Size
				pages += int64(d.Unread)
				if d.Short {
					short++
				}
			case ok && !s.pending[id]:
				faults++
				reasons[d.Fault]++
			}
			if s.pending[id] {
				pending++
			}
			if s.stale[id] {
				stale++
			}
		}

		report := plugin.Report{State: plugin.StateReady, Confirmation: s.held[c.ID], Counters: []plugin.Counter{
			{Label: "Documents", Value: indexed}, {Label: "Taille", Value: bytes, Bytes: true},
		}}
		count := func(label string, value int64) {
			if value > 0 {
				report.Counters = append(report.Counters, plugin.Counter{Label: label, Value: value})
			}
		}
		count("À indexer", pending)
		count("Illisibles", faults)
		unread := 0
		for _, n := range s.unread[c.ID] {
			unread += n
		}
		count("D'un format non lu", int64(unread))
		count("Au-delà de la limite", int64(s.over[c.ID]))

		var messages []string
		if slices.ContainsFunc(c.Rules, func(r rule) bool { return s.down[r.Location] }) {
			report.State = plugin.StateWarning
			messages = append(messages, "Un emplacement ne répond pas : ses documents déjà indexés restent consultables.")
		}
		if faults > 0 {
			report.State = plugin.StateWarning
			var parts []string
			for _, reason := range slices.Sorted(maps.Keys(reasons)) {
				parts = append(parts, fmt.Sprintf("%s (%d)", reason, reasons[reason]))
			}
			messages = append(messages, "Documents laissés de côté : "+strings.Join(parts, ", ")+".")
		}
		if pages > 0 {
			report.State = plugin.StateWarning
			messages = append(messages, fmt.Sprintf("Pages numérisées non lues dans des documents indexés : %d.", pages))
		}
		if short > 0 {
			report.State = plugin.StateWarning
			messages = append(messages, fmt.Sprintf("Tableurs trop grands, indexés en partie : %d.", short))
		}
		if stale > 0 {
			report.State = plugin.StateWarning
			messages = append(messages, fmt.Sprintf("Documents modifiés que le serveur n'a pas pu relire : %d. Leur version précédente reste consultable.", stale))
		}
		if s.over[c.ID] > 0 {
			report.State = plugin.StateWarning
			messages = append(messages, "La limite de vos collections est atteinte : les documents en trop ne sont pas indexés.")
		}
		if s.held[c.ID] != nil {
			report.State = plugin.StateWarning
		}
		if pending > 0 && report.State == plugin.StateReady {
			report.State = plugin.StateWorking
		}
		if indexed+pending+faults+int64(unread) == 0 && len(messages) == 0 {
			messages = append(messages, "Aucun fichier retenu par les règles.")
		}
		if unread > 0 {
			messages = append(messages, "Formats non lus : "+formats(s.unread[c.ID])+".")
		}
		if s.index.byWords {
			messages = append(messages, "Recherche par mots seulement : aucun modèle n'est installé.")
		}
		report.Message = strings.Join(messages, " ")

		if err := s.server.Report(c.ID, report); err != nil {
			return err
		}
	}

	return nil
}
