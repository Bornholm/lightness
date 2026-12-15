package definitions

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bornholm/lightness/internal/core/service"
)

// CommandsDir holds the commands of the conversation: <name>.md, a front
// matter with description and argument-hint, then the text sent to the
// agent, with $ARGUMENTS where the arguments go.
const CommandsDir = "commands"

// Command is a command of the conversation as the directory holds it.
type Command struct {
	Key          string
	Description  string
	ArgumentHint string
	Content      string
	Digest       string
}

// commands reads the commands of the directory.
func (l *loader) commands() []Command {
	listed, err := os.ReadDir(filepath.Join(l.root, CommandsDir))
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		l.problem(CommandsDir, "illisible (%s)", err)

		return nil
	}

	names := make([]string, 0, len(listed))

	for _, entry := range listed {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || path.Ext(name) != ".md" {
			continue
		}

		names = append(names, strings.TrimSuffix(name, ".md"))
	}

	sort.Strings(names)

	var commands []Command

	for _, key := range names {
		where := path.Join(CommandsDir, key+".md")

		switch {
		case !service.CommandName.MatchString(key):
			l.problem(where, "le nom d'une commande est en minuscules, chiffres, « - » et « _ », et commence par une lettre")

			continue
		case isBuiltin(key):
			l.problem(where, "/%s est une commande de base : elle ne se remplace pas", key)

			continue
		}

		data, ok := l.read(where, service.MaxCommandBytes)
		if !ok {
			continue
		}

		spec, err := service.ParseCommand(data)
		if err != nil {
			l.problem(where, "%s", err)

			continue
		}

		commands = append(commands, Command{
			Key: key, Description: spec.Description, ArgumentHint: spec.ArgumentHint, Content: spec.Content,
			Digest: digest(spec.Description, spec.ArgumentHint, spec.Content),
		})
	}

	return commands
}

func isBuiltin(name string) bool {
	for _, builtin := range service.BuiltinCommands {
		if builtin == name {
			return true
		}
	}

	return false
}
