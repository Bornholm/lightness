package http_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/lightness/internal/core/model"
	httpserver "github.com/bornholm/lightness/internal/http"
	"github.com/bornholm/lightness/internal/testkit"
)

// wasmModule assembles a small WebAssembly binary: a program that imports
// one function from importFrom, "module" or "module.function", and, unless
// start is "", exports its entry point under that name. "module.global:"
// imports a global of that name instead of a function.
func wasmModule(importFrom, start string) []byte {
	desc := []byte{0, 0} // a function of type 0
	if name, ok := strings.CutSuffix(importFrom, ":"); ok {
		importFrom, desc = name, []byte{3, 0x7f, 0} // an immutable i32 global
	}

	from, field, ok := strings.Cut(importFrom, ".")
	if !ok {
		field = "f"
	}

	name := func(s string) []byte { return append([]byte{byte(len(s))}, s...) }
	section := func(id byte, payload ...[]byte) []byte {
		body := bytes.Join(payload, nil)

		return append([]byte{id, byte(len(body))}, body...)
	}

	out := []byte("\x00asm\x01\x00\x00\x00")
	out = append(out, section(1, []byte{1, 0x60, 0, 0})...)                    // one type: () -> ()
	out = append(out, section(2, []byte{1}, name(from), name(field), desc)...) // one import
	out = append(out, section(3, []byte{1, 0})...)                             // one function of that type

	if start != "" {
		out = append(out, section(7, []byte{1}, name(start), []byte{0, 1})...)
	}

	return append(out, section(10, []byte{1, 2, 0, 0x0b})...) // its empty body
}

const wasi = "wasi_snapshot_preview1"

type modulesOut struct {
	Modules []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		SHA256      string `json:"sha256"`
	} `json:"shell_modules"`
	// ShellTools is where the tools of hardness are, empty without them.
	ShellTools string `json:"shell_tools"`
	Tools      []struct {
		Spec struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"spec"`
	} `json:"tools"`
}

// An administrator adds a WebAssembly module to the shell as a command: the
// session of a user lists it when the policy allows its name, and the page
// fetches its code by digest.
func TestShellModules(t *testing.T) {
	dir := t.TempDir()
	a := newAgentApp(t, 8000, func(opts *httpserver.Options) { opts.Definitions.Dir = dir })
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	// post puts a module in the directory of definitions and asks for a
	// synchronization, as client. A module the synchronization refuses is
	// taken out again: a directory that is wrong applies nothing.
	post := func(client *testkit.Client, name, description string, code []byte) int {
		t.Helper()

		module := filepath.Join(dir, "modules", filepath.FromSlash(name))
		if err := os.MkdirAll(module, 0o755); err != nil {
			t.Fatalf("%+v", err)
		}

		manifest, _ := json.Marshal(map[string]string{"description": description})
		for file, content := range map[string][]byte{"module.yaml": manifest, "module.wasm": code} {
			if err := os.WriteFile(filepath.Join(module, file), content, 0o644); err != nil {
				t.Fatalf("%+v", err)
			}
		}

		res := client.Form("/admin/definitions/sync", nil)

		if last, err := a.Store.LastDefinitionSync(t.Context()); res.StatusCode != http.StatusOK || err != nil || !last.OK {
			top, _, _ := strings.Cut(name, "/")
			_ = os.RemoveAll(filepath.Join(dir, "modules", top))
		}

		return res.StatusCode
	}

	installed := func() []string {
		t.Helper()

		modules, err := a.Store.ListShellModules(t.Context())
		if err != nil {
			t.Fatalf("%+v", err)
		}

		names := make([]string, 0, len(modules))
		for _, module := range modules {
			names = append(names, module.Name)
		}

		return names
	}

	session := func() modulesOut {
		t.Helper()

		var out modulesOut
		if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil, &out); status != http.StatusOK {
			t.Fatalf("the session answered %d", status)
		}

		return out
	}

	shellExec := func(out modulesOut) string {
		for _, tool := range out.Tools {
			if tool.Spec.Name == "shell_exec" {
				return tool.Spec.Description
			}
		}

		return ""
	}

	good := wasmModule(wasi, "_start")

	// What the shell could not run is refused at the door.
	for name, attempt := range map[string]struct {
		command string
		code    []byte
	}{
		"a command of the shell":         {"cat", good},
		"a builtin of the interpreter":   {"cd", good},
		"the name of the file modules":   {model.WasmCommand, good},
		"an upper case name":             {"Sonde", good},
		"a name with a slash":            {"a/b", good},
		"not WebAssembly":                {"sonde", []byte("#!/bin/sh\necho no\n")},
		"an import outside WASI":         {"sonde", wasmModule("env", "_start")},
		"another function of the loader": {"sonde", wasmModule("hardness_dl.open", "_start")},
		"the loader as a global":         {"sonde", wasmModule("hardness_dl.load:", "_start")},
		"WASI as a global":               {"sonde", wasmModule(wasi+".args_get:", "_start")},
		"a library without _start":       {"sonde", wasmModule(wasi, "")},
		"an entry point of another name": {"sonde", wasmModule(wasi, "main")},
		"a truncated file":               {"sonde", good[:len(good)-3]},
		"an empty file":                  {"sonde", nil},
	} {
		post(admin, attempt.command, "", attempt.code)

		if names := installed(); len(names) != 0 {
			t.Fatalf("%s: the module was installed: %v", name, names)
		}
	}

	// Only an administrator synchronizes.
	if status := post(a.client, "sonde", "", good); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Errorf("a user posting a module got %d", status)
	}

	if names := installed(); len(names) != 0 {
		t.Fatalf("a user installed a module: %v", names)
	}

	// The loader of libraries of hardness is the one import allowed besides
	// WASI: CPython loads numpy with it.
	post(admin, "sonde", "", wasmModule("hardness_dl.load", "_start"))

	if names := installed(); len(names) != 1 || names[0] != "sonde" {
		t.Fatalf("a module importing the loader of libraries was not installed: %v", names)
	}

	post(admin, "sonde", "Sonde de test", good)

	if names := installed(); len(names) != 1 || names[0] != "sonde" {
		t.Fatalf("the module was not installed: %v", names)
	}

	// A new module waits for an administrator to turn it on.
	if out := session(); len(out.Modules) != 0 {
		t.Fatalf("a module nobody turned on is offered: %+v", out.Modules)
	}

	// The tools of hardness are there for every user, as a build has them:
	// the shell fetches them by the address the session names.
	if tools := session().ShellTools; tools != "" {
		if status, code := a.client.Raw(http.MethodGet, tools, nil); status != http.StatusOK || !bytes.HasPrefix(code, []byte("\x00asm")) {
			t.Errorf("%s answered %d", tools, status)
		}

		if res := a.NewClient().Do(http.MethodGet, tools, "", nil); res.StatusCode == http.StatusOK {
			t.Errorf("%s answered %d to nobody", tools, res.StatusCode)
		}
	}

	admin.Form("/admin/modules/enable", url.Values{"name": {"sonde"}})

	if _, page := admin.Raw(http.MethodGet, "/admin/modules", nil); !strings.Contains(string(page), "Sonde de test") {
		t.Errorf("the administration does not list the module")
	}

	// The role allows every command: the wildcard covers a module of the
	// catalogue, and the model is told of the command.
	out := session()
	if len(out.Modules) != 1 || out.Modules[0].Name != "sonde" || out.Modules[0].Description != "Sonde de test" {
		t.Fatalf("the session does not list the module: %+v", out.Modules)
	}

	if description := shellExec(out); !strings.Contains(description, "sonde (Sonde de test)") || strings.Contains(description, "WebAssembly") {
		t.Errorf("unexpected description of shell_exec: %q", description)
	}

	// The agent is told what a refused write looks like from a module.
	if description := shellExec(out); !strings.Contains(description, "cat file > /dev/null") {
		t.Errorf("the description of shell_exec does not say how to recover a refused write: %q", description)
	}

	// The page fetches the code by digest, signed in.
	path := "/api/shell-modules/" + out.Modules[0].SHA256

	res := a.client.Do(http.MethodGet, path, "", nil)
	code := new(bytes.Buffer)
	_, _ = code.ReadFrom(res.Body)
	_ = res.Body.Close()

	if res.StatusCode != http.StatusOK || !bytes.Equal(code.Bytes(), good) || res.Header.Get("Content-Type") != "application/wasm" {
		t.Errorf("the code answered %d, %q, %d bytes", res.StatusCode, res.Header.Get("Content-Type"), code.Len())
	}

	// It comes gzipped: the client of Go asks for it, and unzips it.
	if !res.Uncompressed {
		t.Errorf("the code did not come gzipped")
	}

	if status, _ := a.NewClient().Raw(http.MethodGet, path, nil); status == http.StatusOK {
		t.Errorf("the code is served to a visitor who is not signed in")
	}

	// The policy speaks of a module by its name, like of any command.
	for name, rule := range map[string]model.ListRule{
		"an allow list without it": {Allow: []string{"cat", "grep"}},
		"a deny":                   {Allow: []string{model.Wildcard}, Deny: []string{"sonde"}},
		"no command at all":        {},
	} {
		a.PublishPolicy("analyst", model.PolicyDocument{
			Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
			Tools: model.ListRule{Allow: allTools}, ShellCommands: rule,
		})

		if out := session(); len(out.Modules) != 0 || strings.Contains(shellExec(out), "sonde") {
			t.Errorf("%s: the module is still offered: %+v", name, out.Modules)
		}
	}

	a.PublishPolicy("analyst", model.PolicyDocument{
		Storages: model.ListRule{Allow: []string{a.storage.ID}}, Models: model.ListRule{Allow: []string{a.modelID}},
		Tools: model.ListRule{Allow: allTools}, ShellCommands: model.ListRule{Allow: []string{"cat", "sonde", model.WasmCommand}},
	})

	out = session()
	if len(out.Modules) != 1 {
		t.Fatalf("a module named in the allow list is not offered: %+v", out.Modules)
	}

	// This role also names the right to run the modules held as files.
	if description := shellExec(out); !strings.Contains(description, "sonde") || !strings.Contains(description, "WebAssembly") {
		t.Errorf("unexpected description of shell_exec: %q", description)
	}

	// Installing under the same name replaces the code and keeps the state.
	other := wasmModule(wasi, "_start")
	other = append(other, 0, 1, 0) // an empty custom section: other bytes, same program
	post(admin, "sonde", "Sonde, seconde version", other)

	out = session()
	if len(out.Modules) != 1 || out.Modules[0].Description != "Sonde, seconde version" || "/api/shell-modules/"+out.Modules[0].SHA256 == path {
		t.Fatalf("the module was not replaced: %+v", out.Modules)
	}

	if status, _ := a.client.Raw(http.MethodGet, path, nil); status != http.StatusNotFound {
		t.Errorf("the replaced code answered %d", status)
	}

	// A disabled module is offered to nobody, and its code is not served.
	admin.Form("/admin/modules/disable", url.Values{"name": {"sonde"}})

	if len(session().Modules) != 0 {
		t.Errorf("a disabled module is still offered")
	}

	if status, _ := a.client.Raw(http.MethodGet, "/api/shell-modules/"+out.Modules[0].SHA256, nil); status != http.StatusNotFound {
		t.Errorf("the code of a disabled module answered %d", status)
	}

	admin.Form("/admin/modules/enable", url.Values{"name": {"sonde"}})

	if len(session().Modules) != 1 {
		t.Errorf("the module did not come back once enabled")
	}

	// A module is larger than the other forms of the administration: one of
	// 10 MiB goes through, one past the limit does not.
	padded := func(size int) []byte {
		custom := append([]byte{1, 'x'}, make([]byte, size)...)
		length := binary.AppendUvarint(nil, uint64(len(custom)))

		return slices.Concat(good, []byte{0}, length, custom)
	}

	post(admin, "gros", "", padded(10<<20))
	post(admin, "enorme", "", padded(model.MaxShellModuleBytes))

	if names := installed(); !slices.Equal(names, []string{"gros", "sonde"}) {
		t.Errorf("unexpected catalogue after the large uploads: %v", names)
	}

	// A module of the directory is not removed by hand: it leaves with
	// its files.
	admin.Form("/admin/modules/delete", url.Values{"name": {"gros"}})

	if names := installed(); !slices.Equal(names, []string{"gros", "sonde"}) {
		t.Errorf("a module of the directory was deleted by hand: %v", names)
	}

	if err := os.RemoveAll(filepath.Join(dir, "modules")); err != nil {
		t.Fatalf("%+v", err)
	}

	admin.Form("/admin/definitions/sync", nil)

	if names := installed(); len(names) != 0 || len(session().Modules) != 0 {
		t.Errorf("the module was not deleted: %v", names)
	}
}

// The policy form of the shell commands shows every name as a pill, the
// ones the server cannot list too, and offers the modules to add.
func TestShellCommandsPolicyForm(t *testing.T) {
	a := newAgentApp(t, 8000)
	admin := a.Login(testkit.Verified(testkit.AdminEmail))

	if err := a.Store.SaveShellModule(t.Context(), &model.ShellModule{Name: "sonde", SHA256: "abc", Enabled: true}, []byte("x"), nil, model.MaxShellModules); err != nil {
		t.Fatalf("%+v", err)
	}

	admin.Form("/admin/policies/role/admin", url.Values{
		"shell_commands_allow":       {"*\ncat"},
		"shell_commands_allow_known": {model.WasmCommand},
		"shell_commands_deny":        {"rm"},
		"shell_commands_deny_known":  {"sonde"},
	})

	_, raw := admin.Raw(http.MethodGet, "/admin/policies/role/admin", nil)
	page := string(raw)

	for _, want := range []string{
		`name="shell_commands_allow_known" value="*" checked`,
		`name="shell_commands_allow_known" value="cat" checked`,
		`name="shell_commands_allow_known" value="wasm" checked`,
		`name="shell_commands_deny_known" value="rm" checked`,
		`name="shell_commands_deny_known" value="sonde" checked`,
		`<datalist id="known-shell_commands-allow"><option value="sonde">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the policy form lacks %q", want)
		}
	}

	if strings.Contains(page, `name="shell_commands_allow_known" value="sonde"`) {
		t.Errorf("a module that is only denied shows as allowed")
	}
}

// tarGz packs files into a gzipped tar archive.
func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("%+v", err)
		}

		_, _ = tw.Write([]byte(content))
	}

	_ = tw.Close()
	_ = gz.Close()

	return buf.Bytes()
}

// A module may bring a base, files it reads below a directory of /usr or
// /opt, such as the standard library of Python: the session names it, and
// the page fetches the archive by digest like the code.
func TestShellModuleBase(t *testing.T) {
	dir := t.TempDir()
	a := newAgentApp(t, 8000, func(opts *httpserver.Options) { opts.Definitions.Dir = dir })
	admin := a.Login(testkit.Verified(testkit.AdminEmail))
	module := filepath.Join(dir, "modules", "lang")
	archive := tarGz(t, map[string]string{"lang/lib.txt": "library"})

	put := func(basePath string, base []byte) bool {
		t.Helper()

		if err := os.MkdirAll(module, 0o755); err != nil {
			t.Fatalf("%+v", err)
		}

		manifest := "description: Langage\nbase:\n  path: " + basePath + "\n  file: lib.tar.gz\n"
		for file, content := range map[string][]byte{"module.yaml": []byte(manifest), "lang.wasm": wasmModule(wasi, "_start"), "lib.tar.gz": base} {
			if err := os.WriteFile(filepath.Join(module, file), content, 0o644); err != nil {
				t.Fatalf("%+v", err)
			}
		}

		admin.Form("/admin/definitions/sync", nil)
		last, err := a.Store.LastDefinitionSync(t.Context())

		return err == nil && last.OK
	}

	for name, attempt := range map[string]struct {
		path    string
		archive []byte
	}{
		"a base over the workspace":   {"/home/user", archive},
		"a base on /usr itself":       {"/usr", archive},
		"a relative path":             {"usr/local/lib", archive},
		"an escape from /usr":         {"/usr/../home", archive},
		"not an archive":              {"/usr/local/lib", []byte("not a tar")},
		"a truncated archive":         {"/usr/local/lib", archive[:len(archive)/2]},
		"a name that leaves the base": {"/usr/local/lib", tarGz(t, map[string]string{"../../home/user/x": "x"})},
		"an absolute name":            {"/usr/local/lib", tarGz(t, map[string]string{"/home/user/x": "x"})},
		"a link":                      {"/usr/local/lib", linkArchive(t)},
		"an empty archive":            {"/usr/local/lib", tarGz(t, nil)},
		"a corrupted gzip checksum":   {"/usr/local/lib", corrupt(archive)},
	} {
		if put(attempt.path, attempt.archive) {
			t.Errorf("%s: the synchronization accepted it", name)
		}
	}

	if !put("/usr/local/lib", archive) {
		t.Fatalf("the module with its base was refused")
	}

	admin.Form("/admin/modules/enable", url.Values{"name": {"lang"}})

	var out struct {
		Modules []struct {
			Name       string `json:"name"`
			BasePath   string `json:"base_path"`
			BaseSHA256 string `json:"base_sha256"`
		} `json:"shell_modules"`
	}
	if status := a.client.JSON(http.MethodGet, "/api/workspaces/"+a.ws+"/session?holder=tab", nil, &out); status != http.StatusOK || len(out.Modules) != 1 {
		t.Fatalf("the session answered %d with %+v", status, out.Modules)
	}

	if out.Modules[0].BasePath != "/usr/local/lib" || out.Modules[0].BaseSHA256 == "" {
		t.Fatalf("the session does not name the base: %+v", out.Modules[0])
	}

	path := "/api/shell-modules/" + out.Modules[0].BaseSHA256
	if status, body := a.client.Raw(http.MethodGet, path, nil); status != http.StatusOK || !bytes.Equal(body, archive) {
		t.Errorf("the archive answered %d, %d bytes", status, len(body))
	}

	if _, page := admin.Raw(http.MethodGet, "/admin/modules", nil); !strings.Contains(string(page), "/usr/local/lib") {
		t.Errorf("the administration does not show where the base goes")
	}

	admin.Form("/admin/modules/disable", url.Values{"name": {"lang"}})

	if status, _ := a.client.Raw(http.MethodGet, path, nil); status != http.StatusNotFound {
		t.Errorf("the archive of a disabled module answered %d", status)
	}
}

// linkArchive packs a symbolic link, which the shell does not unpack.
func linkArchive(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "lien", Linkname: "/home/user", Typeflag: tar.TypeSymlink}); err != nil {
		t.Fatalf("%+v", err)
	}

	_ = tw.Close()

	return buf.Bytes()
}

// corrupt changes the CRC of the trailer of a gzip stream, after the tar.
func corrupt(archive []byte) []byte {
	out := slices.Clone(archive)
	out[len(out)-8] ^= 0xff

	return out
}
