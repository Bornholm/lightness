package service

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// The variables a header or an imposed argument may name. The list is
// closed and a template has no logic: a value is the text with each
// variable replaced.
const (
	VarUserID        = "user.id"
	VarUserEmail     = "user.email"
	VarUserName      = "user.name"
	VarUserRole      = "user.role"
	VarWorkspaceID   = "workspace.id"
	VarWorkspaceName = "workspace.name"
	VarCallID        = "call.id"
	VarSecret        = "secret"
	// VarUserKey is the key the user typed, in the user_key mode only.
	VarUserKey = "user.key"
)

// TemplateVariables lists every variable, in the order the administration
// shows them.
var TemplateVariables = []string{VarUserID, VarUserEmail, VarUserName, VarUserRole, VarWorkspaceID, VarWorkspaceName, VarCallID, VarSecret, VarUserKey}

// secretVariable tells the variables whose value is a secret: they go in
// headers only, and are never encoded into another value.
func secretVariable(name string) bool {
	return name == VarSecret || name == VarUserKey
}

var templateVariable = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)

// ErrTemplate is the kind of every error of a template.
var ErrTemplate = errors.New("invalid template")

// TemplateVariablesOf returns the variables a template names, in order and
// without repeats. It fails on an unknown variable and on braces that do
// not form one.
func TemplateVariablesOf(template string) ([]string, error) {
	var names []string

	for _, match := range templateVariable.FindAllStringSubmatch(template, -1) {
		name := match[1]
		if !slices.Contains(TemplateVariables, name) {
			return nil, errors.Wrapf(ErrTemplate, "unknown variable {{%s}}", name)
		}

		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	if rest := templateVariable.ReplaceAllString(template, ""); strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
		return nil, errors.Wrap(ErrTemplate, "unbalanced braces")
	}

	return names, nil
}

// TemplateValues are the values of the variables for one request.
type TemplateValues map[string]string

// renderTemplate replaces the variables of a template checked before.
func renderTemplate(template string, values TemplateValues) string {
	return templateVariable.ReplaceAllStringFunc(template, func(match string) string {
		name := templateVariable.FindStringSubmatch(match)[1]

		return values[name]
	})
}

// renderHeader renders the value of a header. A value of a variable that
// holds a line break, a control or a non-ASCII character is percent-encoded,
// so it cannot add a header or break the request. A secret or a key that
// holds one is refused: encoding it would send another secret.
func renderHeader(template string, values TemplateValues) (string, error) {
	var failed error

	out := templateVariable.ReplaceAllStringFunc(template, func(match string) string {
		name := templateVariable.FindStringSubmatch(match)[1]
		value := values[name]

		if headerSafe(value) {
			return value
		}

		if secretVariable(name) {
			failed = errors.Wrap(ErrTemplate, "the secret holds a character a header cannot carry")

			return ""
		}

		return percentEncode(value)
	})

	if failed != nil {
		return "", failed
	}

	if !headerSafe(out) {
		return "", errors.Wrap(ErrTemplate, "the header holds a character a header cannot carry")
	}

	return out, nil
}

func headerSafe(value string) bool {
	for i := 0; i < len(value); i++ {
		if c := value[i]; c < 0x20 || c > 0x7e {
			return false
		}
	}

	return true
}

func percentEncode(value string) string {
	var b strings.Builder

	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x20 || c > 0x7e || c == '%' {
			fmt.Fprintf(&b, "%%%02X", c)

			continue
		}

		b.WriteByte(c)
	}

	return b.String()
}
