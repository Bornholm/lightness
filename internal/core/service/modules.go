package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/policy"
	"github.com/bornholm/lightness/internal/core/port"
)

// ShellModuleError is a refusal the administrator can act on. Its message
// is shown as it is.
type ShellModuleError struct {
	Message string
}

func (e *ShellModuleError) Error() string { return "shell module refused: " + e.Message }

func refuseModule(format string, args ...any) error {
	return errors.WithStack(&ShellModuleError{Message: fmt.Sprintf(format, args...)})
}

// ShellModules keeps the WebAssembly modules an administrator adds to the
// shell as commands. The browser of each user runs them: the server only
// stores and serves their code.
type ShellModules struct {
	Store port.ShellModuleStore
	Now   func() time.Time
	// CommandTaken tells whether a name is a command of the shell itself.
	// A module of that name would keep the shell from starting.
	CommandTaken func(name string) bool
}

func (m *ShellModules) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}

	return time.Now()
}

func (m *ShellModules) taken(name string) bool {
	return name == model.WasmCommand || m.CommandTaken != nil && m.CommandTaken(name)
}

// List returns the catalogue, by name.
func (m *ShellModules) List(ctx context.Context) ([]model.ShellModule, error) {
	modules, err := m.Store.ListShellModules(ctx)

	return modules, errors.WithStack(err)
}

// Install adds a module to the catalogue, or replaces the code and the
// description of the one of that name. A new module starts enabled; a
// replaced one keeps its state.
func (m *ShellModules) Install(ctx context.Context, name, description string, code []byte) (*model.ShellModule, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)

	switch {
	case !model.ValidShellModuleName(name):
		return nil, refuseModule("Le nom « %s » n'est pas valide : une lettre minuscule, puis des minuscules, des chiffres, « - » ou « _ », 32 caractères au plus.", name)
	case m.taken(name):
		return nil, refuseModule("« %s » est déjà une commande du shell.", name)
	case len(description) > 200:
		return nil, refuseModule("La description dépasse 200 caractères.")
	case len(code) > model.MaxShellModuleBytes:
		return nil, refuseModule("Le module dépasse %d Mio.", model.MaxShellModuleBytes>>20)
	}

	if err := checkWASI(code); err != nil {
		return nil, refuseModule("Ce fichier n'est pas un module utilisable : %s.", err)
	}

	sum := sha256.Sum256(code)
	now := m.now()
	module := &model.ShellModule{
		Name: name, Description: description, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(code)),
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}

	if existing, err := m.Store.GetShellModule(ctx, name); err == nil {
		module.Enabled = existing.Enabled
	} else if !errors.Is(err, port.ErrNotFound) {
		return nil, errors.WithStack(err)
	}

	switch err := m.Store.SaveShellModule(ctx, module, code, model.MaxShellModules); {
	case errors.Is(err, port.ErrConflict):
		return nil, refuseModule("Le catalogue contient déjà %d modules, le maximum.", model.MaxShellModules)
	case err != nil:
		return nil, errors.WithStack(err)
	}

	return module, nil
}

// SetEnabled turns a module on or off for everyone.
func (m *ShellModules) SetEnabled(ctx context.Context, name string, enabled bool) error {
	return errors.WithStack(m.Store.SetShellModuleEnabled(ctx, name, enabled))
}

// Delete removes a module and its code.
func (m *ShellModules) Delete(ctx context.Context, name string) error {
	return errors.WithStack(m.Store.DeleteShellModule(ctx, name))
}

// Code returns the code whose digest is sha256, for an enabled module.
func (m *ShellModules) Code(ctx context.Context, sha256 string) ([]byte, error) {
	module, code, err := m.Store.GetShellModuleCode(ctx, sha256)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	if !module.Enabled {
		return nil, errors.WithStack(port.ErrNotFound)
	}

	return code, nil
}

// Usable returns the modules the shell of a principal offers: enabled,
// allowed by the policy under their name, and not hidden by another command.
// reserved lists the commands of server tools, which keep their names.
func (m *ShellModules) Usable(ctx context.Context, set policy.Set, restriction policy.Restriction, reserved []string) ([]model.ShellModule, error) {
	modules, err := m.Store.ListShellModules(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	allow, deny := set.ShellCommands(restriction)
	usable := make([]model.ShellModule, 0, len(modules))

	for _, module := range modules {
		switch {
		case !module.Enabled:
		// A version of the shell may bring a command of the name of a
		// module installed before it: the command of the shell wins.
		case m.taken(module.Name), slices.Contains(reserved, module.Name):
		case slices.Contains(deny, module.Name):
		case allow != nil && !slices.Contains(allow, module.Name):
		default:
			usable = append(usable, module)
		}
	}

	return usable, nil
}

const wasiModule = "wasi_snapshot_preview1"

// checkWASI reads the structure of a WebAssembly binary and reports why the
// shell could not run it: it must import from WASI preview 1 only, and
// export its entry point _start. The browser validates the code itself; this
// only refuses early what would never start.
func checkWASI(code []byte) error {
	if len(code) < 8 || !bytes.Equal(code[:4], []byte("\x00asm")) {
		return errors.New("ce n'est pas un fichier WebAssembly")
	}

	if binary.LittleEndian.Uint32(code[4:8]) != 1 {
		return errors.New("c'est un composant ou une version de WebAssembly que le shell n'exécute pas")
	}

	r := &wasmReader{data: code[8:]}
	start := false

	for !r.done() {
		id := r.byte()
		section := r.sub(r.u32())

		if r.err != nil {
			return errors.New("le fichier est tronqué")
		}

		switch id {
		case 2:
			for n := section.u32(); n > 0 && section.err == nil; n-- {
				from, field := section.name(), section.name()
				if section.err == nil && from != wasiModule {
					return errors.Errorf("il importe « %s.%s », hors de WASI preview 1", from, field)
				}

				section.importDesc()
			}
		case 7:
			for n := section.u32(); n > 0 && section.err == nil; n-- {
				name, kind := section.name(), section.byte()
				section.u32()

				if name == "_start" && kind == 0 {
					start = true
				}
			}
		}

		if section.err != nil {
			return errors.New("sa structure est illisible")
		}
	}

	if !start {
		return errors.New("il n'exporte pas de fonction _start : il faut un programme, pas une bibliothèque")
	}

	return nil
}

// wasmReader reads the fields of a WebAssembly binary. After a failure
// every read returns zero and err is set.
type wasmReader struct {
	data []byte
	err  error
}

func (r *wasmReader) done() bool { return r.err != nil || len(r.data) == 0 }

func (r *wasmReader) fail() { r.err, r.data = errors.New("malformed"), nil }

func (r *wasmReader) byte() byte {
	if len(r.data) == 0 {
		r.fail()

		return 0
	}

	b := r.data[0]
	r.data = r.data[1:]

	return b
}

// u32 reads an unsigned LEB128 integer of 32 bits.
func (r *wasmReader) u32() uint32 {
	var v uint64

	for shift := uint(0); shift < 35; shift += 7 {
		b := r.byte()
		v |= uint64(b&0x7f) << shift

		if b&0x80 == 0 {
			if v > 0xffffffff {
				r.fail()
			}

			return uint32(v)
		}
	}

	r.fail()

	return 0
}

func (r *wasmReader) sub(n uint32) *wasmReader {
	if r.err != nil || uint64(n) > uint64(len(r.data)) {
		r.fail()

		return &wasmReader{err: errors.New("malformed")}
	}

	sub := &wasmReader{data: r.data[:n]}
	r.data = r.data[n:]

	return sub
}

func (r *wasmReader) name() string {
	return string(r.sub(r.u32()).data)
}

// limits skips the limits of a table or of a memory.
func (r *wasmReader) limits() {
	flags := r.byte()
	if flags > 7 {
		r.fail()

		return
	}

	// Bit 2 marks 64-bit bounds: they are LEB128 integers either way, of
	// more bytes than u32 reads.
	if flags&4 != 0 {
		r.fail()

		return
	}

	r.u32()

	if flags&1 != 0 {
		r.u32()
	}
}

// importDesc skips what an import describes.
func (r *wasmReader) importDesc() {
	switch r.byte() {
	case 0: // function: its type
		r.u32()
	case 1: // table: element type, limits
		r.byte()
		r.limits()
	case 2: // memory
		r.limits()
	case 3: // global: value type, mutability
		r.byte()
		r.byte()
	default:
		r.fail()
	}
}
