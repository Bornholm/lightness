// A reader for the part of YAML the manifests and the front matters of
// design plugins use: block mappings and sequences, flow sequences and
// mappings, plain and quoted scalars, block scalars. It reads true, false
// and null as such and leaves every other scalar a string, numbers
// included: a version "1.0" stays "1.0". It throws on what it does not
// read (anchors, tags, tabs for indentation, several documents), so that a
// caller falls back rather than trusts a wrong value.

class YamlError extends Error {
  constructor(message, line) {
    super(`ligne ${line + 1} : ${message}`);
    this.name = "YamlError";
  }
}

/** Cuts the comment of a line, outside quotes. */
function uncomment(text) {
  let quote = "";
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quote) {
      if (c === "\\" && quote === '"') i++;
      else if (c === quote) quote = "";
    } else if (c === '"' || c === "'") {
      // A quote opens a quoted scalar only at the start of a value.
      const before = text.slice(0, i).trimEnd();
      if (before === "" || /[:,\[{-]$/.test(before)) quote = c;
    } else if (c === "#" && (i === 0 || /\s/.test(text[i - 1]))) {
      return text.slice(0, i);
    }
  }
  return text;
}

function plain(text) {
  switch (text) {
    case "":
    case "~":
    case "null":
    case "Null":
    case "NULL":
      return null;
    case "true":
    case "True":
    case "TRUE":
      return true;
    case "false":
    case "False":
    case "FALSE":
      return false;
    default:
      return text;
  }
}

const ESCAPES = { n: "\n", t: "\t", r: "\r", 0: "\0", '"': '"', "\\": "\\", "/": "/", " ": " ", b: "\b", f: "\f", e: "\x1b" };

/** Reads a quoted scalar that starts at text[0]; returns it and what follows. */
function quoted(text, line) {
  const quote = text[0];
  let out = "";
  for (let i = 1; i < text.length; i++) {
    const c = text[i];
    if (quote === "'") {
      if (c !== "'") out += c;
      else if (text[i + 1] === "'") {
        out += "'";
        i++;
      } else return [out, text.slice(i + 1)];
    } else if (c === "\\") {
      const next = text[++i];
      if (next === "u" || next === "x") {
        const size = next === "u" ? 4 : 2;
        out += String.fromCharCode(parseInt(text.slice(i + 1, i + 1 + size), 16));
        i += size;
      } else if (next in ESCAPES) out += ESCAPES[next];
      else throw new YamlError(`échappement \\${next} inconnu`, line);
    } else if (c === '"') return [out, text.slice(i + 1)];
    else out += c;
  }
  return null; // not closed on this text
}

/** Tells whether the brackets and the quotes of a flow value are closed. */
function balanced(text) {
  let depth = 0;
  let quote = "";
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quote) {
      if (c === "\\" && quote === '"') i++;
      else if (c === quote) quote = "";
    } else if (c === '"' || c === "'") quote = c;
    else if (c === "[" || c === "{") depth++;
    else if (c === "]" || c === "}") depth--;
  }
  return depth <= 0 && !quote;
}

/** Reads a flow value ([a, b], {a: b}, a scalar) at text[pos]. */
function flow(text, pos, line) {
  const skip = () => {
    while (pos < text.length && /\s/.test(text[pos])) pos++;
  };
  const value = () => {
    skip();
    const c = text[pos];
    if (c === "[") {
      pos++;
      const list = [];
      for (;;) {
        skip();
        if (text[pos] === "]") {
          pos++;
          return list;
        }
        list.push(value());
        skip();
        if (text[pos] === ",") pos++;
        else if (text[pos] !== "]") throw new YamlError("séquence mal fermée", line);
      }
    }
    if (c === "{") {
      pos++;
      const map = {};
      for (;;) {
        skip();
        if (text[pos] === "}") {
          pos++;
          return map;
        }
        const key = scalar(":");
        skip();
        if (text[pos] !== ":") throw new YamlError("« : » attendu dans un mapping", line);
        pos++;
        map[String(key)] = value();
        skip();
        if (text[pos] === ",") pos++;
        else if (text[pos] !== "}") throw new YamlError("mapping mal fermé", line);
      }
    }
    return scalar("");
  };
  const scalar = (stop) => {
    skip();
    if (text[pos] === '"' || text[pos] === "'") {
      const read = quoted(text.slice(pos), line);
      if (!read) throw new YamlError("guillemet non fermé", line);
      pos = text.length - read[1].length;
      return read[0];
    }
    let end = pos;
    while (end < text.length && !",]}".includes(text[end]) && !(stop && text[end] === stop && (end + 1 >= text.length || /[\s,\]}]/.test(text[end + 1])))) end++;
    const out = text.slice(pos, end).trim();
    pos = end;
    return plain(out);
  };
  const out = value();
  skip();
  if (pos < text.length) throw new YamlError("texte inattendu après une valeur", line);
  return out;
}

/** Finds the key of "key: rest"; null when the text is not a mapping entry. */
function entry(text, line) {
  if (text[0] === '"' || text[0] === "'") {
    const read = quoted(text, line);
    if (!read) return null;
    const rest = read[1].trimStart();
    if (rest[0] !== ":" || (rest.length > 1 && !/\s/.test(rest[1]))) return null;
    return [read[0], rest.slice(1).trim()];
  }
  if ("[{&*!|>%@`".includes(text[0])) return null;
  for (let i = 0; i < text.length; i++) {
    if (text[i] === ":" && (i + 1 === text.length || /\s/.test(text[i + 1]))) {
      const key = text.slice(0, i).trimEnd();
      return key === "" ? null : [key, text.slice(i + 1).trim()];
    }
  }
  return null;
}

const isItem = (text) => text === "-" || text.startsWith("- ");

class Parser {
  constructor(source) {
    this.raw = source.replace(/^﻿/, "").replace(/\r\n?/g, "\n").split("\n");
    this.lines = this.raw.map((raw, n) => {
      const text = uncomment(raw);
      const indent = text.length - text.trimStart().length;
      if (text.slice(0, indent).includes("\t")) throw new YamlError("tabulation dans l'indentation", n);
      return { indent, text: text.trim() };
    });
    this.i = 0;
  }

  /** The next line that holds something, without consuming it. */
  peek() {
    while (this.i < this.lines.length && this.lines[this.i].text === "") this.i++;
    return this.i < this.lines.length ? this.lines[this.i] : null;
  }

  document() {
    let line = this.peek();
    if (line && line.text === "---") {
      this.i++;
      line = this.peek();
    }
    if (!line) return null;
    const out = this.node(line.indent);
    const rest = this.peek();
    if (rest && rest.text !== "...") throw new YamlError("contenu inattendu", this.i);
    return out;
  }

  node(indent) {
    const line = this.peek();
    if (isItem(line.text)) return this.sequence(indent);
    if (entry(line.text, this.i)) return this.mapping(indent);
    this.i++;
    return this.inline(line.text, indent - 1);
  }

  mapping(indent) {
    const map = {};
    for (;;) {
      const line = this.peek();
      if (!line || line.indent < indent) return map;
      if (line.indent > indent) throw new YamlError("indentation inattendue", this.i);
      const pair = entry(line.text, this.i);
      if (!pair) throw new YamlError("« clé: valeur » attendu", this.i);
      this.i++;
      const [key, rest] = pair;
      if (rest !== "") {
        map[key] = this.inline(rest, indent);
        continue;
      }
      const next = this.peek();
      if (next && next.indent > indent) map[key] = this.node(next.indent);
      // A sequence may sit at the indentation of its key.
      else if (next && next.indent === indent && isItem(next.text)) map[key] = this.sequence(indent);
      else map[key] = null;
    }
  }

  sequence(indent) {
    const list = [];
    for (;;) {
      const line = this.peek();
      if (!line || line.indent < indent || !isItem(line.text)) return list;
      if (line.indent > indent) throw new YamlError("indentation inattendue", this.i);
      const rest = line.text.slice(1).trimStart();
      if (rest === "") {
        this.i++;
        const next = this.peek();
        list.push(next && next.indent > indent ? this.node(next.indent) : null);
        continue;
      }
      // "- key: value" and "- - item" open a block where their text starts.
      const inner = indent + (line.text.length - rest.length);
      if (isItem(rest) || entry(rest, this.i)) {
        this.lines[this.i] = { indent: inner, text: rest };
        list.push(this.node(inner));
        continue;
      }
      this.i++;
      list.push(this.inline(rest, indent));
    }
  }

  /** Reads a value that starts on the line of its key or of its dash. */
  inline(text, parent) {
    const start = this.i - 1;
    if (/^[|>][+-]?$/.test(text)) return this.block(text, parent);
    if (/^[|>]/.test(text) || "&*!%@`".includes(text[0])) throw new YamlError("syntaxe YAML non prise en charge", start);
    if (text[0] === "[" || text[0] === "{") {
      while (!balanced(text)) {
        if (this.i >= this.lines.length) throw new YamlError("valeur mal fermée", start);
        text += " " + this.lines[this.i++].text;
      }
      return flow(text, 0, start);
    }
    if (text[0] === '"' || text[0] === "'") {
      let read = quoted(text, start);
      // A quoted scalar may run over several lines: they fold into spaces.
      while (!read) {
        if (this.i >= this.lines.length) throw new YamlError("guillemet non fermé", start);
        text += " " + this.raw[this.i++].trim();
        read = quoted(text, start);
      }
      if (uncomment(read[1]).trim() !== "") throw new YamlError("texte inattendu après un guillemet", start);
      return read[0];
    }
    // A plain scalar continues on the lines that are indented further.
    const parts = [text];
    for (;;) {
      const next = this.peek();
      if (!next || next.indent <= parent) break;
      parts.push(next.text);
      this.i++;
    }
    return parts.length === 1 ? plain(text) : parts.join(" ");
  }

  /** Reads a block scalar: "|" keeps the lines, ">" folds them. */
  block(header, parent) {
    const taken = [];
    let indent = -1;
    while (this.i < this.raw.length) {
      const raw = this.raw[this.i];
      if (raw.trim() === "") {
        taken.push("");
        this.i++;
        continue;
      }
      const lead = raw.length - raw.trimStart().length;
      if (lead <= parent) break;
      if (indent < 0) indent = lead;
      if (lead < indent) break;
      taken.push(raw.slice(indent));
      this.i++;
    }
    let trailing = 0;
    while (taken.length && taken[taken.length - 1] === "") {
      taken.pop();
      trailing++;
    }
    let out;
    if (header[0] === "|") out = taken.join("\n");
    else {
      out = "";
      for (let n = 0; n < taken.length; n++) {
        const line = taken[n];
        if (n === 0) out = line;
        else if (line === "") out += "\n";
        else if (taken[n - 1] === "" || /^\s/.test(line) || /^\s/.test(taken[n - 1])) out += (taken[n - 1] === "" ? "" : "\n") + line;
        else out += " " + line;
      }
    }
    if (header.endsWith("-")) return out;
    if (header.endsWith("+")) return out + "\n".repeat(trailing + (taken.length ? 1 : 0));
    return taken.length ? out + "\n" : "";
  }
}

/** Reads one YAML document. Throws an error that names the line. */
export function parseYaml(source) {
  return new Parser(String(source)).document();
}
