// Reads the YAML of the manifests and of the front matters of design
// plugins, with js-yaml. It reads true, false and null as such and leaves
// every other scalar a string, numbers included: a version "1.0" stays
// "1.0", as the fields of a plugin are text.
//
// js-yaml.mjs is the browser build of the js-yaml package: build.sh copies
// it into the archive, and the link beside this file serves the tests.
import { FAILSAFE_SCHEMA, Schema, YAMLException, boolCoreTag, load, nullCoreTag } from "./js-yaml.mjs";

const SCHEMA = new Schema([...FAILSAFE_SCHEMA.tags, nullCoreTag, boolCoreTag]);

/** Parses one YAML document, null when there is none. It throws an error that names the line. */
export function parseYaml(source) {
  try {
    return load(String(source ?? ""), { schema: SCHEMA }) ?? null;
  } catch (err) {
    if (!(err instanceof YAMLException)) throw err;
    // A file with nothing but comments holds no document.
    if (!err.mark && /input is empty/.test(err.reason)) return null;
    throw new Error(err.mark ? `ligne ${err.mark.line + 1} : ${err.reason}` : `YAML : ${err.reason}`);
  }
}
