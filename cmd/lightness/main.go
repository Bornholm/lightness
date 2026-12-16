// Command lightness runs the lightness server, and the maintenance commands
// that back it up, restore it and verify its storage.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/bornholm/lightness/internal/adapter/knowledge"
	"github.com/bornholm/lightness/internal/backup"
	"github.com/bornholm/lightness/internal/config"
	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
	"github.com/bornholm/lightness/internal/core/service"
	"github.com/bornholm/lightness/internal/defaults"
	"github.com/bornholm/lightness/internal/definitions"
	"github.com/bornholm/lightness/internal/sandbox"
	"github.com/bornholm/lightness/internal/setup"
	"github.com/pkg/errors"
)

// errUsage means the command line was wrong; the message is already shown.
var errUsage = errors.New("usage")

// errProblems means verify found something wrong; the report is already
// shown.
var errProblems = errors.New("problems found")

const usage = `Utilisation : lightness [commande] [options]

Commandes :
  serve                      démarre le serveur (commande par défaut)
  backup -o FICHIER          exporte la base et les objets référencés dans une archive
  restore -i FICHIER [-force]
                             restaure une archive dans une base vide
  verify [-deep]             vérifie que les objets des révisions courantes sont présents
  knowledge rebuild          vide l'index des bases de connaissances et remet chaque
                             document en file d'indexation, après une restauration
  definitions check          vérifie le dossier des définitions, sans rien changer
  definitions sync           applique le dossier des définitions à la base
  definitions export -o DOSSIER
                             écrit les modèles de workspace, skills et modules de la base
                             sous la forme d'un dossier de définitions

La configuration est lue dans les variables d'environnement LIGHTNESS_*.
Arrêtez le serveur avant une restauration.
`

func main() {
	err := run(os.Args[1:])

	switch {
	case err == nil:
	case errors.Is(err, errUsage):
		os.Exit(2)
	case errors.Is(err, errProblems):
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "[FATAL] %+v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}

	switch command {
	case "serve":
		return withConfig(args, "serve", nil, serve)
	case "backup":
		var output string

		return withConfig(args, "backup", func(fs *flag.FlagSet) {
			fs.StringVar(&output, "o", "", "fichier de l'archive à écrire (- pour la sortie standard)")
		}, func(ctx context.Context, conf *config.Config) error {
			if output == "" {
				fmt.Fprintln(os.Stderr, "L'option -o est obligatoire.")

				return errUsage
			}

			return runBackup(ctx, conf, output)
		})
	case "restore":
		var (
			input string
			force bool
		)

		return withConfig(args, "restore", func(fs *flag.FlagSet) {
			fs.StringVar(&input, "i", "", "fichier de l'archive à restaurer")
			fs.BoolVar(&force, "force", false, "remplace le contenu d'une base qui contient déjà des données")
		}, func(ctx context.Context, conf *config.Config) error {
			if input == "" {
				fmt.Fprintln(os.Stderr, "L'option -i est obligatoire.")

				return errUsage
			}

			return runRestore(ctx, conf, input, force)
		})
	case "verify":
		var deep bool

		return withConfig(args, "verify", func(fs *flag.FlagSet) {
			fs.BoolVar(&deep, "deep", false, "relit chaque objet et contrôle son empreinte SHA-256")
		}, func(ctx context.Context, conf *config.Config) error {
			return runVerify(ctx, conf, deep)
		})
	case "knowledge":
		action := ""
		if len(args) > 0 {
			action, args = args[0], args[1:]
		}

		return withConfig(args, "knowledge "+action, nil, func(ctx context.Context, conf *config.Config) error {
			if action != "rebuild" {
				fmt.Fprintln(os.Stderr, "Utilisation : lightness knowledge rebuild")

				return errUsage
			}

			return runKnowledgeRebuild(ctx, conf)
		})
	case "definitions":
		action := ""
		if len(args) > 0 {
			action, args = args[0], args[1:]
		}

		var output string

		return withConfig(args, "definitions "+action, func(fs *flag.FlagSet) {
			if action == "export" {
				fs.StringVar(&output, "o", "", "dossier à écrire, vide ou absent")
			}
		}, func(ctx context.Context, conf *config.Config) error {
			switch {
			case action == "export" && output != "":
				return runDefinitionsExport(ctx, conf, output)
			case action == "export":
				fmt.Fprintln(os.Stderr, "L'option -o est obligatoire.")

				return errUsage
			case action == "check" || action == "sync":
				return runDefinitions(ctx, conf, action == "sync")
			default:
				fmt.Fprintln(os.Stderr, "Utilisation : lightness definitions check | sync | export -o DOSSIER")

				return errUsage
			}
		})
	case "help", "-h", "-help", "--help":
		fmt.Fprint(os.Stdout, usage)

		return nil
	default:
		fmt.Fprintf(os.Stderr, "Commande inconnue : %q\n\n%s", command, usage)

		return errUsage
	}
}

// withConfig parses the flags of a command, reads the configuration,
// installs the logger and runs the command until it ends or a signal
// arrives.
func withConfig(args []string, name string, flags func(*flag.FlagSet), fn func(context.Context, *config.Config) error) error {
	fs := flag.NewFlagSet("lightness "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if flags != nil {
		flags(fs)
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}

		return errUsage
	}

	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "Argument inattendu : %q\n", fs.Arg(0))

		return errUsage
	}

	conf, err := config.Parse()
	if err != nil {
		return errors.WithStack(err)
	}

	setup.Logger(conf.Logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return fn(ctx, conf)
}

func serve(ctx context.Context, conf *config.Config) error {
	app, err := setup.New(ctx, conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = app.Close() }()

	if len(conf.IdentityProviders) == 0 {
		slog.Warn("no identity provider is configured: nobody can sign in", slog.String("variable", config.Prefix+"IDPS"))
	}

	server := &http.Server{
		Addr:              conf.HTTP.Address,
		Handler:           app.Server,
		ReadHeaderTimeout: 10 * time.Second,
		// No read or write timeout: a turn streams for minutes and a file
		// upload can be slow. An idle connection is closed, though.
		IdleTimeout: 2 * time.Minute,
	}

	failed := make(chan error, 1)

	go func() {
		slog.Info("listening", slog.String("address", conf.HTTP.Address), slog.String("base_url", conf.HTTP.BaseURL))

		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			failed <- errors.WithStack(err)
		}
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return errors.WithStack(server.Shutdown(shutdown))
}

// runBackup writes the archive to a temporary file next to the target and
// renames it only once complete, so a failed backup never leaves a
// truncated archive under the expected name. The archive holds the data of
// every user: it is created readable by its owner only.
func runBackup(ctx context.Context, conf *config.Config, output string) error {
	store, factory, err := setup.Maintenance(conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = store.Close() }()

	if output == "-" {
		skipped, err := backup.Export(ctx, store, factory, os.Stdout)
		printSkipped(os.Stderr, skipped)

		return errors.WithStack(err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(output), "."+filepath.Base(output)+".*.partial")
	if err != nil {
		return errors.WithStack(err)
	}
	defer os.Remove(tmp.Name())

	skipped, err := backup.Export(ctx, store, factory, tmp)
	if err != nil {
		tmp.Close()

		return errors.WithStack(err)
	}

	if err := tmp.Sync(); err != nil {
		tmp.Close()

		return errors.WithStack(err)
	}

	if err := tmp.Close(); err != nil {
		return errors.WithStack(err)
	}

	if err := os.Rename(tmp.Name(), output); err != nil {
		return errors.WithStack(err)
	}

	fmt.Fprintf(os.Stderr, "Sauvegarde écrite dans %s.\n", output)
	printSkipped(os.Stderr, skipped)

	return nil
}

// printSkipped lists the workspaces whose files the archive does not hold.
func printSkipped(w io.Writer, skipped []backup.Skipped) {
	if len(skipped) == 0 {
		return
	}

	fmt.Fprintf(w, "%d workspaces ou bases de connaissances sur un emplacement personnel : leurs fichiers restent chez leur propriétaire et ne sont pas dans l'archive.\n", len(skipped))

	for _, s := range skipped {
		if s.BaseID != "" {
			fmt.Fprintf(w, "  base %s (emplacement %s, « %s »)\n", s.BaseID, s.StorageID, s.StorageName)

			continue
		}

		fmt.Fprintf(w, "  workspace %s (emplacement %s, « %s »)\n", s.WorkspaceID, s.StorageID, s.StorageName)
	}
}

// runKnowledgeRebuild empties the index directory and has the workers of
// the server index every document again. The index follows from the
// deposited files and the workspaces, which stay untouched.
func runKnowledgeRebuild(ctx context.Context, conf *config.Config) error {
	if conf.Knowledge.Dir == "" {
		return errors.New("LIGHTNESS_KNOWLEDGE_DIR is empty: the knowledge bases are disabled")
	}

	store, _, err := setup.Maintenance(conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = store.Close() }()

	if err := knowledge.Reset(conf.Knowledge.Dir); err != nil {
		return errors.WithStack(err)
	}

	engine, err := knowledge.Open(ctx, knowledge.Config{Dir: conf.Knowledge.Dir})
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = engine.Close() }()

	bases := &service.Knowledge{Store: store, Engine: engine}

	count, err := bases.Rebuild(ctx)
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "Index vidé. %d base(s) de connaissances à réindexer : le serveur s'en charge à son démarrage.\n", count)

	return nil
}

func runRestore(ctx context.Context, conf *config.Config, input string, force bool) error {
	file, err := os.Open(input)
	if err != nil {
		return errors.WithStack(err)
	}
	defer file.Close()

	store, factory, err := setup.Maintenance(conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = store.Close() }()

	err = backup.Restore(ctx, store, factory, file, backup.RestoreOptions{Force: force})
	if errors.Is(err, backup.ErrNotEmpty) {
		fmt.Fprintln(os.Stderr, "La base contient déjà des données. Relancez avec -force pour remplacer tout son contenu.")

		return errProblems
	}
	if err != nil {
		return errors.WithStack(err)
	}

	fmt.Fprintln(os.Stderr, "Restauration terminée. Les sessions ne sont pas restaurées : chacun devra se reconnecter.")

	return nil
}

func runVerify(ctx context.Context, conf *config.Config, deep bool) error {
	store, factory, err := setup.Maintenance(conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = store.Close() }()

	report, err := backup.Verify(ctx, store, factory, backup.VerifyOptions{Deep: deep})
	if err != nil {
		return errors.WithStack(err)
	}

	printReport(os.Stdout, report, deep)

	if !report.OK() {
		return errProblems
	}

	return nil
}

// shippedExtensions returns the service of the extensions, told of the ones
// the server ships with: the directory cannot hold one of the same name.
func shippedExtensions(conf *config.Config, store port.ExtensionStore) (*service.Extensions, error) {
	extensions := &service.Extensions{Store: store}

	if !conf.DefaultExtensions {
		return extensions, nil
	}

	packages, err := defaults.Packages()
	if err != nil {
		return nil, err
	}

	return extensions, extensions.Reserve(packages)
}

// runDefinitions checks the directory of definitions and, with apply,
// applies it as the server does at start. The server may be running: the
// next workspace opened sees the change. A check alone opens no database:
// it runs where there is only the directory, as in continuous integration.
func runDefinitions(ctx context.Context, conf *config.Config, apply bool) error {
	if conf.DefinitionsDir == "" {
		fmt.Fprintf(os.Stderr, "La variable %sDEFINITIONS_DIR ne désigne aucun dossier.\n", config.Prefix)

		return errUsage
	}

	if !apply {
		extensions, err := shippedExtensions(conf, nil)
		if err != nil {
			return err
		}

		checker := &definitions.Syncer{Dir: conf.DefinitionsDir, Modules: &service.ShellModules{CommandTaken: sandbox.CommandTaken}, Extensions: extensions}

		tree, problems, err := checker.Check()
		if err != nil {
			return errors.WithStack(err)
		}

		if len(problems) > 0 {
			printProblems(problems)

			return errProblems
		}

		fmt.Fprintf(os.Stdout, "Définitions valides : %d modèles de workspace, %d skills, %d modules, %d collections, %d extensions, %d commandes.\n", len(tree.Templates), len(tree.Skills), len(tree.Modules), len(tree.Collections), len(tree.Extensions), len(tree.Commands))

		return nil
	}

	store, _, err := setup.Maintenance(conf)
	if err != nil {
		return errors.WithStack(err)
	}

	defer func() { _ = store.Close() }()

	extensions, err := shippedExtensions(conf, store)
	if err != nil {
		return err
	}

	s := &definitions.Syncer{Dir: conf.DefinitionsDir, Store: store, Modules: &service.ShellModules{Store: store, CommandTaken: sandbox.CommandTaken}, Extensions: extensions}

	audit := func(status string) {
		_ = store.AppendAudit(ctx, &model.AuditEntry{
			Actor: "cli", Action: "definitions.sync", Target: conf.DefinitionsDir,
			Decision: "allowed", Status: status, StartedAt: time.Now(),
		})
	}

	outcome, err := s.Sync(ctx)
	if err != nil {
		audit("error")

		return errors.WithStack(err)
	}

	if !outcome.OK {
		audit("refused")
		printProblems(outcome.Problems)

		return errProblems
	}

	audit("ok")

	for _, group := range []struct {
		label string
		names []string
	}{{"ajouté", outcome.Added}, {"mis à jour", outcome.Updated}, {"retiré", outcome.Removed}} {
		for _, name := range group.names {
			fmt.Fprintf(os.Stdout, "%s : %s\n", group.label, name)
		}
	}

	fmt.Fprintf(os.Stdout, "Définitions appliquées : %d ajoutées, %d mises à jour, %d retirées. Une nouvelle définition arrive désactivée, sauf une extension que le dossier active.\n",
		len(outcome.Added), len(outcome.Updated), len(outcome.Removed))

	return nil
}

func printProblems(problems []string) {
	fmt.Fprintf(os.Stderr, "%d problème(s), rien n'est appliqué :\n", len(problems))

	for _, problem := range problems {
		fmt.Fprintln(os.Stderr, "  "+problem)
	}
}

// runDefinitionsExport writes what the database holds as a directory of
// definitions.
func runDefinitionsExport(ctx context.Context, conf *config.Config, output string) error {
	store, _, err := setup.Maintenance(conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = store.Close() }()

	count, err := definitions.Export(ctx, store, output)
	if err != nil {
		return errors.WithStack(err)
	}

	fmt.Fprintf(os.Stdout, "%d définitions écrites dans %s.\n", count, output)

	return nil
}

func printReport(w io.Writer, report *backup.Report, deep bool) {
	mode := "présence et taille"
	if deep {
		mode = "présence, taille et empreinte"
	}

	fmt.Fprintf(w, "Vérification (%s) : %d espaces de travail actifs, %d objets contrôlés.\n", mode, report.Workspaces, report.Objects)

	printFindings(w, report.Unreachable, report.Problems)

	if !report.Personal.Empty() {
		fmt.Fprintln(w, "Emplacements personnels (à la charge de leurs propriétaires, sans effet sur le code de sortie) :")
		printFindings(w, report.Personal.Unreachable, report.Personal.Problems)
	}

	switch {
	case report.Clean():
		fmt.Fprintln(w, "Aucun problème détecté.")
	case report.OK():
		fmt.Fprintln(w, "Aucun problème détecté sur les emplacements de l'instance.")
	}
}

func printFindings(w io.Writer, unreachable []backup.UnreachableLocation, problems []backup.WorkspaceProblems) {
	for _, down := range unreachable {
		owner := ""
		if down.OwnerID != "" {
			owner = ", propriétaire " + down.OwnerID
		}

		fmt.Fprintf(w, "Emplacement injoignable %s (%s%s) : %s. Espaces non vérifiés : %d.\n", down.StorageID, down.Name, owner, down.Reason, len(down.Workspaces))
		for _, id := range down.Workspaces {
			fmt.Fprintf(w, "  espace %s\n", id)
		}
	}

	for _, ws := range problems {
		fmt.Fprintf(w, "Espace %s (emplacement %s) :\n", ws.WorkspaceID, ws.StorageID)
		if ws.Error != "" {
			fmt.Fprintf(w, "  manifeste illisible : %s\n", ws.Error)
		}
		for _, p := range ws.Missing {
			fmt.Fprintf(w, "  manquant : %s (%s)\n", p.Path, p.SHA256)
		}
		for _, p := range ws.Corrupt {
			fmt.Fprintf(w, "  altéré : %s (%s) : %s\n", p.Path, p.SHA256, p.Detail)
		}
		for _, p := range ws.Unreadable {
			fmt.Fprintf(w, "  illisible : %s (%s) : %s\n", p.Path, p.SHA256, p.Detail)
		}
	}
}
