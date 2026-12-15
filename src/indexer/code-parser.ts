import { readFileSync } from "node:fs";
import { basename, dirname, extname } from "node:path";

import Parser, { type Language, type SyntaxNode } from "tree-sitter";
import JavaScript from "tree-sitter-javascript";
import Python from "tree-sitter-python";
import TypeScriptGrammars from "tree-sitter-typescript";
import DartParser, { type SyntaxNode as DartSyntaxNode } from "@sengac/tree-sitter";
import Dart from "@sengac/tree-sitter-dart";
import { Parser as WasmParser, type Node as WasmNode } from "web-tree-sitter";

import {
  DynamicGrammarLoader,
  type DynamicGrammarName
} from "./dynamic-grammar.js";

export type CodeLanguage =
  | "javascript"
  | "typescript"
  | "python"
  | "dart"
  | "go"
  | "rust"
  | "java"
  | "csharp"
  | "ruby"
  | "php"
  | "sql";

export type CodeSymbol = {
  name: string;
  type: "function" | "class" | "method" | "arrow_function";
  filePath: string;
  lineStart: number;
  lineEnd: number;
  language: CodeLanguage;
  bodyText: string;
  signatureText: string;
};

type SymbolType = CodeSymbol["type"];

const JS_EXTENSIONS = new Set([".js", ".jsx", ".mjs", ".cjs"]);
const TS_EXTENSIONS = new Set([".ts", ".tsx", ".mts", ".cts"]);
const PY_EXTENSIONS = new Set([".py"]);
const DART_EXTENSIONS = new Set([".dart"]);
const SQL_EXTENSIONS = new Set([".sql"]);
const DYNAMIC_EXTENSIONS = new Map<string, DynamicGrammarName>([
  [".go", "go"],
  [".rs", "rust"],
  [".java", "java"],
  [".cs", "csharp"],
  [".rb", "ruby"],
  [".php", "php"]
]);
const { tsx, typescript } = TypeScriptGrammars;

export class CodeParser {
  constructor(private readonly dynamicGrammars: DynamicGrammarLoader = new DynamicGrammarLoader()) {}

  parseFile(filePath: string): CodeSymbol[] {
    const language = detectLanguage(filePath);
    if (!language) {
      return [];
    }

    try {
      const source = readFileSync(filePath, "utf8");
      if (language === "sql") {
        return parseSqlSymbols(source, filePath);
      }
      if (language === "dart") {
        return parseDartSymbols(source, filePath);
      }

      const parser = new Parser();
      parser.setLanguage(loadLanguage(filePath, language));

      const tree = parser.parse(source);
      return extractSymbols(tree.rootNode, source, filePath, language);
    } catch (error: unknown) {
      // Native tree-sitter bindings can fail on Windows or with mismatched Node ABI.
      // Fall back to WASM-based parsing for TypeScript and JavaScript.
      if (language === "typescript" || language === "javascript") {
        return [];
      }
      const message = error instanceof Error ? error.message : String(error);
      const ext = extname(filePath).toLowerCase();
      console.error(`Warning: failed to parse ${filePath} (ext: ${ext}, parser: native tree-sitter): ${message}`);
      return [];
    }
  }

  async parseFileAsync(filePath: string): Promise<CodeSymbol[]> {
    const language = detectLanguage(filePath);
    if (!language) {
      return this.parseFile(filePath);
    }

    // Go, Rust, Java, C#: always use WASM parser (no native bindings bundled)
    if (isWasmOnlyLanguage(language)) {
      try {
        const source = readFileSync(filePath, "utf8");
        const grammar = await this.dynamicGrammars.load(language);
        const parser = new WasmParser();
        parser.setLanguage(grammar);
        const tree = parser.parse(source);
        if (!tree) {
          return [];
        }
        return extractDynamicSymbols(tree.rootNode, source, filePath, language);
      } catch (error: unknown) {
        const message = error instanceof Error ? error.message : String(error);
        const ext = extname(filePath).toLowerCase();
        console.error(`Warning: failed to parse ${filePath} (ext: ${ext}, parser: WASM): ${message}`);
        return [];
      }
    }

    // TypeScript, JavaScript, Python, Dart: try native parser first.
    // If native fails for TS/JS, fall back to WASM.
    try {
      const symbols = this.parseFile(filePath);
      if (symbols.length || (language !== "typescript" && language !== "javascript")) return symbols;
      // parseFile catches native errors, so an empty result must also try WASM.
      throw new Error("Native parser returned no symbols");
    } catch {
      if (language === "typescript" || language === "javascript") {
        try {
          const source = readFileSync(filePath, "utf8");
          const grammar = await this.dynamicGrammars.load(language);
          const parser = new WasmParser();
          parser.setLanguage(grammar);
          const tree = parser.parse(source);
          if (!tree) {
            return [];
          }
          console.error(`Info: native tree-sitter failed for ${filePath}, fell back to WASM parser successfully.`);
          return extractDynamicSymbols(tree.rootNode, source, filePath, language);
        } catch (wasmError: unknown) {
          const message = wasmError instanceof Error ? wasmError.message : String(wasmError);
          console.error(`Warning: both native and WASM parsers failed for ${filePath}: ${message}`);
          return [];
        }
      }
      return [];
    }
  }
}

function detectLanguage(filePath: string): CodeLanguage | null {
  const extension = extname(filePath).toLowerCase();

  if (JS_EXTENSIONS.has(extension)) {
    return "javascript";
  }

  if (TS_EXTENSIONS.has(extension)) {
    return "typescript";
  }

  if (PY_EXTENSIONS.has(extension)) {
    return "python";
  }

  if (DART_EXTENSIONS.has(extension)) {
    return "dart";
  }

  if (SQL_EXTENSIONS.has(extension)) {
    return "sql";
  }

  const dynamicLanguage = DYNAMIC_EXTENSIONS.get(extension);
  if (dynamicLanguage) {
    return dynamicLanguage;
  }

  return null;
}

function loadLanguage(filePath: string, language: CodeLanguage): Language {
  if (language === "javascript") {
    return JavaScript;
  }

  if (language === "python") {
    return Python;
  }

  if (language === "dart" || language === "sql" || isWasmOnlyLanguage(language)) {
    throw new Error(`${language} uses a dedicated parser runtime`);
  }

  return extname(filePath).toLowerCase() === ".tsx" ? tsx : typescript;
}

function isDynamicLanguage(language: CodeLanguage): language is DynamicGrammarName {
  return (
    language === "go" ||
    language === "rust" ||
    language === "java" ||
    language === "csharp" ||
    language === "typescript" ||
    language === "javascript" ||
    language === "ruby" ||
    language === "php"
  );
}

function isWasmOnlyLanguage(language: CodeLanguage): language is Exclude<DynamicGrammarName, "typescript" | "javascript"> {
  return isDynamicLanguage(language) && language !== "typescript" && language !== "javascript";
}

function extractDynamicSymbols(
  rootNode: WasmNode,
  source: string,
  filePath: string,
  language: DynamicGrammarName
): CodeSymbol[] {
  const symbols: CodeSymbol[] = [];

  function visit(node: WasmNode): void {
    if (node.type === "ERROR" || node.isMissing) {
      return;
    }

    const type = dynamicSymbolType(node, language);
    if (type) {
      const nameNode = node.childForFieldName("name") ??
        node.namedChildren.find(
          (child): child is WasmNode => child !== null && isDynamicNameNode(child)
        );
      if (nameNode && nameNode.type !== "ERROR" && !nameNode.isMissing) {
        symbols.push(createDynamicSymbol(node, nameNode.text, type, source, filePath, language));
      }
    }

    for (const child of node.namedChildren) {
      if (child) visit(child);
    }
  }

  visit(rootNode);
  return symbols;
}

function dynamicSymbolType(
  node: WasmNode,
  language: DynamicGrammarName
): SymbolType | null {
  if (language === "go") {
    if (node.type === "function_declaration") return "function";
    if (node.type === "method_declaration") return "method";
    if (node.type === "type_spec") return "class";
  }

  if (language === "rust") {
    if (node.type === "function_item") {
      return hasDynamicAncestor(node, "impl_item") ? "method" : "function";
    }
    if (["struct_item", "enum_item", "trait_item"].includes(node.type)) return "class";
  }

  if (language === "java") {
    if (["method_declaration", "constructor_declaration"].includes(node.type)) return "method";
    if (
      ["class_declaration", "interface_declaration", "enum_declaration", "record_declaration"].includes(
        node.type
      )
    ) return "class";
  }

  if (language === "ruby") {
    if (["method", "singleton_method"].includes(node.type)) return "method";
    if (["class", "module"].includes(node.type)) return "class";
  }
  if (language === "php") {
    if (node.type === "function_definition") return "function";
    if (node.type === "method_declaration") return "method";
    if (["class_declaration", "interface_declaration", "trait_declaration", "enum_declaration"].includes(node.type)) return "class";
  }

  if (language === "typescript" || language === "javascript") {
    if (node.type === "function_declaration") return "function";
    if (node.type === "class_declaration") return "class";
    if (node.type === "method_definition") return "method";
    if (node.type === "arrow_function") return "arrow_function";
  }
  if (language === "csharp") {
    if (
      [
        "class_declaration",
        "interface_declaration",
        "struct_declaration",
        "enum_declaration",
        "record_declaration"
      ].includes(node.type)
    ) {
      return "class";
    }

    if (
      node.type === "method_declaration" ||
      node.type === "constructor_declaration"
    ) {
      return "method";
    }
  }

  return null;
}

function createDynamicSymbol(
  node: WasmNode,
  name: string,
  type: SymbolType,
  source: string,
  filePath: string,
  language: DynamicGrammarName
): CodeSymbol {
  const bodyNode = node.childForFieldName("body") ?? node.namedChildren.find(
    (child): child is WasmNode =>
      child !== null && ["block", "class_body", "declaration_list"].includes(child.type)
  );
  const signatureEnd = bodyNode?.startIndex ?? node.endIndex;

  return {
    name,
    type,
    filePath,
    lineStart: node.startPosition.row + 1,
    lineEnd: node.endPosition.row + 1,
    language,
    bodyText: source.slice(node.startIndex, node.endIndex),
    signatureText: compactSignature(source.slice(node.startIndex, signatureEnd))
  };
}

function hasDynamicAncestor(node: WasmNode, type: string): boolean {
  let current = node.parent;
  while (current) {
    if (current.type === type) return true;
    current = current.parent;
  }
  return false;
}

function isDynamicNameNode(node: WasmNode): boolean {
  return ["identifier", "type_identifier"].includes(node.type);
}

function extractSymbols(
  rootNode: SyntaxNode,
  source: string,
  filePath: string,
  language: CodeLanguage
): CodeSymbol[] {
  const symbols: CodeSymbol[] = [];

  function visit(node: SyntaxNode): void {
    if (node.type === "ERROR" || node.isMissing) {
      return;
    }

    const symbol = symbolFromNode(node, source, filePath, language);
    if (symbol) {
      symbols.push(symbol);
    }

    if (node.type === "decorated_definition") {
      return;
    }

    for (const child of node.namedChildren) {
      visit(child);
    }
  }

  visit(rootNode);

  return symbols;
}

function symbolFromNode(
  node: SyntaxNode,
  source: string,
  filePath: string,
  language: CodeLanguage
): CodeSymbol | null {
  if (language === "python") {
    return pythonSymbolFromNode(node, source, filePath, language);
  }

  return jsTsSymbolFromNode(node, source, filePath, language);
}

function jsTsSymbolFromNode(
  node: SyntaxNode,
  source: string,
  filePath: string,
  language: CodeLanguage
): CodeSymbol | null {
  if (node.type === "function_declaration") {
    return createSymbol(node, readName(node), "function", source, filePath, language);
  }

  if (node.type === "class_declaration") {
    return createSymbol(node, readName(node), "class", source, filePath, language);
  }

  if (node.type === "method_definition") {
    return createSymbol(node, readName(node), "method", source, filePath, language);
  }

  if (node.type === "arrow_function") {
    return createSymbol(
      node,
      readAssignedArrowName(node),
      "arrow_function",
      source,
      filePath,
      language
    );
  }

  if (node.type === "call_expression") {
    const edgeHandlerName = readEdgeServeHandlerName(node, filePath);
    if (edgeHandlerName) {
      return createSymbol(node, edgeHandlerName, "function", source, filePath, language);
    }
  }

  return null;
}

function pythonSymbolFromNode(
  node: SyntaxNode,
  source: string,
  filePath: string,
  language: CodeLanguage
): CodeSymbol | null {
  if (node.type === "class_definition") {
    return createSymbol(node, readName(node), "class", source, filePath, language);
  }

  if (node.type === "function_definition") {
    return createSymbol(
      node,
      readName(node),
      isInsideClass(node) ? "method" : "function",
      source,
      filePath,
      language
    );
  }

  if (node.type === "decorated_definition") {
    return decoratedPythonSymbolFromNode(node, source, filePath, language);
  }

  return null;
}

function decoratedPythonSymbolFromNode(
  node: SyntaxNode,
  source: string,
  filePath: string,
  language: CodeLanguage
): CodeSymbol | null {
  const innerDefinition = node.namedChildren.find(
    (child) => child.type === "function_definition" || child.type === "class_definition"
  );

  if (!innerDefinition) {
    return null;
  }

  const symbolType: SymbolType =
    innerDefinition.type === "class_definition"
      ? "class"
      : isInsideClass(node)
        ? "method"
        : "function";

  return createSymbol(
    node,
    readName(innerDefinition),
    symbolType,
    source,
    filePath,
    language
  );
}

function createSymbol(
  node: SyntaxNode,
  name: string | null,
  type: SymbolType,
  source: string,
  filePath: string,
  language: CodeLanguage
): CodeSymbol | null {
  if (!name) {
    return null;
  }

  return {
    name,
    type,
    filePath,
    lineStart: node.startPosition.row + 1,
    lineEnd: node.endPosition.row + 1,
    language,
    bodyText: source.slice(node.startIndex, node.endIndex),
    signatureText: readSignatureText(node, source)
  };
}

function readSignatureText(node: SyntaxNode, source: string): string {
  const bodyNode =
    node.childForFieldName("body") ??
    node.namedChildren.find((child) => child.type === "statement_block" || child.type === "block");
  const endIndex = bodyNode?.startIndex ?? node.endIndex;
  return compactSignature(source.slice(node.startIndex, endIndex));
}

function parseDartSymbols(source: string, filePath: string): CodeSymbol[] {
  const parser = new DartParser();
  parser.setLanguage(Dart);
  let tree = parser.parse(source);
  if (tree.rootNode.hasError) {
    const sanitized = sanitizeDart38ForTreeSitter(source);
    if (sanitized !== source) {
      tree = parser.parse(sanitized);
    }
  }
  const symbols: CodeSymbol[] = [];

  function visit(node: DartSyntaxNode): void {
    if (node.startIndex === node.endIndex) {
      return;
    }

    if (node.type === "ERROR") {
      for (const child of node.namedChildren) {
        visit(child);
      }
      return;
    }

    if (
      node.type === "class_definition" ||
      node.type === "mixin_declaration" ||
      node.type === "enum_declaration" ||
      node.type === "extension_declaration" ||
      node.type === "extension_type_declaration"
    ) {
      const nameNode =
        node.childForFieldName("name") ??
        node.namedChildren.find((child) => child.type === "identifier");
      if (nameNode && nameNode.type !== "ERROR" && nameNode.text.trim()) {
        symbols.push(createDartSymbol(node, nameNode.text, "class", source, filePath));
      }
    } else if (node.type === "method_signature") {
      const name = readDartCallableName(node);
      if (name) {
        symbols.push(
          createDartSymbol(
            extendThroughDartBody(node),
            name,
            "method",
            source,
            filePath,
            node
          )
        );
      }
    } else if (
      (node.type === "constructor_signature" ||
        node.type === "constant_constructor_signature") &&
      node.parent?.type !== "method_signature"
    ) {
      const name = readDartCallableName(node);
      if (name) {
        symbols.push(createDartSymbol(node, name, "method", source, filePath));
      }
    } else if (
      (node.type === "function_signature" ||
        node.type === "getter_signature" ||
        node.type === "setter_signature") &&
      node.parent?.type !== "method_signature"
    ) {
      const nameNode = node.childForFieldName("name") ??
        node.namedChildren.find((child) => child.type === "identifier");
      if (nameNode && nameNode.type !== "ERROR" && nameNode.text.trim()) {
        symbols.push(
          createDartSymbol(
            extendThroughDartBody(node),
            nameNode.text,
            isInsideDartClass(node) ? "method" : "function",
            source,
            filePath,
            node
          )
        );
      }
    }

    for (const child of node.namedChildren) {
      visit(child);
    }
  }

  visit(tree.rootNode);
  return symbols;
}

/**
 * Byte-length-preserving normalizer for Dart 3.8+ null-aware collection/map
 * elements (e.g. `'key': ?value`, `[?item]`), replacing only the unary `?`
 * prefix with a single space outside strings/comments so `@sengac/tree-sitter-dart`
 * parses without AST errors while exact byte offsets and line numbers remain
 * identical to the original source.
 */
export function sanitizeDart38ForTreeSitter(source: string): string {
  if (!source.includes("?")) {
    return source;
  }

  const out = source.split("");
  const len = source.length;
  let i = 0;
  let lastNonWs = "";
  let changed = false;

  while (i < len) {
    const c = source[i];
    const next = source[i + 1];

    // Line comment
    if (c === "/" && next === "/") {
      while (i < len && source[i] !== "\n") {
        i += 1;
      }
      continue;
    }

    // Block comment
    if (c === "/" && next === "*") {
      i += 2;
      while (i < len - 1 && !(source[i] === "*" && source[i + 1] === "/")) {
        i += 1;
      }
      i += 2;
      continue;
    }

    // Raw or normal triple-quoted / single-line strings
    const isRawString = c === "r" && (next === '"' || next === "'") && !/[A-Za-z0-9_$]/.test(lastNonWs);
    if (isRawString || c === '"' || c === "'") {
      const quoteIndex = isRawString ? i + 1 : i;
      const q = source[quoteIndex];
      const isTriple = source[quoteIndex + 1] === q && source[quoteIndex + 2] === q;
      i = quoteIndex + (isTriple ? 3 : 1);

      if (isTriple) {
        while (i < len - 2) {
          if (!isRawString && source[i] === "\\") {
            i += 2;
            continue;
          }
          if (source[i] === q && source[i + 1] === q && source[i + 2] === q) {
            i += 3;
            break;
          }
          i += 1;
        }
      } else {
        while (i < len && source[i] !== "\n") {
          if (!isRawString && source[i] === "\\") {
            i += 2;
            continue;
          }
          if (source[i] === q) {
            i += 1;
            break;
          }
          i += 1;
        }
      }
      lastNonWs = q ?? "";
      continue;
    }

    if (
      c === "?" &&
      (lastNonWs === ":" || lastNonWs === "," || lastNonWs === "[" || lastNonWs === "{") &&
      next !== undefined &&
      next !== "?" &&
      next !== "." &&
      next !== "[" &&
      /[A-Za-z_$'"[{0-9(]/.test(next)
    ) {
      out[i] = " ";
      changed = true;
      i += 1;
      continue;
    }

    if (!/\s/.test(c)) {
      lastNonWs = c;
    }
    i += 1;
  }

  return changed ? out.join("") : source;
}

function createDartSymbol(
  bodyNode: DartSyntaxNode,
  name: string,
  type: SymbolType,
  source: string,
  filePath: string,
  signatureNode: DartSyntaxNode = bodyNode
): CodeSymbol {
  const dartClassBody = signatureNode.namedChildren.find(
    (child) => child.type === "class_body"
  );
  const signatureEnd = dartClassBody?.startIndex ?? signatureNode.endIndex;

  return {
    name,
    type,
    filePath,
    lineStart: signatureNode.startPosition.row + 1,
    lineEnd: bodyNode.endPosition.row + 1,
    language: "dart",
    bodyText: source.slice(signatureNode.startIndex, bodyNode.endIndex),
    signatureText: compactSignature(
      source.slice(signatureNode.startIndex, signatureEnd)
    )
  };
}

function extendThroughDartBody(node: DartSyntaxNode): DartSyntaxNode {
  const sibling = node.nextNamedSibling;
  return sibling?.type === "function_body" ? sibling : node;
}

function readDartCallableName(node: DartSyntaxNode): string | null {
  const queue = [...node.namedChildren];
  while (queue.length > 0) {
    const current = queue.shift();
    if (!current) {
      continue;
    }

    const nameNode = current.childForFieldName("name");
    if (nameNode) {
      return nameNode.text;
    }
    if (current.type === "identifier") {
      return current.text;
    }
    queue.push(...current.namedChildren);
  }

  return null;
}

function isInsideDartClass(node: DartSyntaxNode): boolean {
  let current = node.parent;
  while (current) {
    if (current.type === "class_definition") {
      return true;
    }
    current = current.parent;
  }
  return false;
}

function compactSignature(value: string): string {
  return value.replace(/\s+/g, " ").trim().replace(/\s*\{$/, "");
}

function readName(node: SyntaxNode): string | null {
  const namedNode = node.childForFieldName("name") ?? node.namedChildren.find(isNameNode);

  return namedNode ? readNodeText(namedNode) : null;
}

function readAssignedArrowName(node: SyntaxNode): string | null {
  const parent = node.parent;
  if (parent?.type !== "variable_declarator") {
    return null;
  }

  const nameNode = parent.childForFieldName("name") ?? parent.namedChildren.find(isNameNode);

  return nameNode ? readNodeText(nameNode) : null;
}

function readNodeText(node: SyntaxNode): string {
  return node.text;
}

function isNameNode(node: SyntaxNode): boolean {
  return (
    node.type === "identifier" ||
    node.type === "type_identifier" ||
    node.type === "property_identifier"
  );
}

function isInsideClass(node: SyntaxNode): boolean {
  let current = node.parent;
  while (current) {
    if (current.type === "class_definition" || current.type === "class_declaration") {
      return true;
    }

    current = current.parent;
  }

  return false;
}

function readEdgeServeHandlerName(node: SyntaxNode, filePath: string): string | null {
  const fnNode = node.childForFieldName("function");
  if (!fnNode) {
    return null;
  }
  const calleeText = fnNode.text.trim();
  if (calleeText !== "Deno.serve" && calleeText !== "serve") {
    return null;
  }

  const argsNode = node.childForFieldName("arguments");
  if (!argsNode || argsNode.namedChildren.length === 0) {
    return null;
  }

  const normalized = filePath.replace(/\\/g, "/");
  const edgeMatch = normalized.match(/\/functions\/([^/]+)\/[^/]+$/);
  if (edgeMatch?.[1]) {
    return `edge:${edgeMatch[1]}`;
  }

  const parentDir = basename(dirname(filePath));
  return parentDir ? `edge:${parentDir}` : calleeText;
}

type SqlStatementSpan = {
  text: string;
  startOffset: number;
  endOffset: number;
};

/**
 * Deterministic PostgreSQL/Supabase SQL symbol extractor supporting tables,
 * views, functions/RPCs (including SECURITY DEFINER), triggers, RLS policies,
 * indexes, and pg_cron schedules.
 */
export function parseSqlSymbols(source: string, filePath: string): CodeSymbol[] {
  const symbols: CodeSymbol[] = [];
  const statements = splitSqlStatements(source);

  for (const statement of statements) {
    const trimmed = statement.text.trim();
    if (!trimmed) {
      continue;
    }

    const leadingWhitespace = statement.text.length - statement.text.trimStart().length;
    const startOffset = statement.startOffset + leadingWhitespace;
    const endOffset = statement.startOffset + statement.text.trimEnd().length;
    const lineStart = offsetToLine(source, startOffset);
    const lineEnd = offsetToLine(source, Math.max(startOffset, endOffset - 1));

    const extracted = extractSqlSymbolFromStatement(trimmed);
    if (!extracted) {
      continue;
    }

    symbols.push({
      name: extracted.name,
      type: extracted.type,
      filePath,
      lineStart,
      lineEnd,
      language: "sql",
      bodyText: trimmed,
      signatureText: extracted.signatureText
    });
  }

  return symbols;
}

function splitSqlStatements(source: string): SqlStatementSpan[] {
  const statements: SqlStatementSpan[] = [];
  let start = 0;
  let index = 0;
  let inSingleQuote = false;
  let inDoubleQuote = false;
  let inLineComment = false;
  let inBlockComment = false;
  let dollarTag: string | null = null;

  while (index < source.length) {
    const char = source[index];
    const next = source[index + 1];

    if (inLineComment) {
      if (char === "\n") {
        inLineComment = false;
      }
      index += 1;
      continue;
    }

    if (inBlockComment) {
      if (char === "*" && next === "/") {
        inBlockComment = false;
        index += 2;
        continue;
      }
      index += 1;
      continue;
    }

    if (dollarTag !== null) {
      if (source.startsWith(dollarTag, index)) {
        index += dollarTag.length;
        dollarTag = null;
        continue;
      }
      index += 1;
      continue;
    }

    if (inSingleQuote) {
      if (char === "'" && next === "'") {
        index += 2;
        continue;
      }
      if (char === "'") {
        inSingleQuote = false;
      }
      index += 1;
      continue;
    }

    if (inDoubleQuote) {
      if (char === '"' && next === '"') {
        index += 2;
        continue;
      }
      if (char === '"') {
        inDoubleQuote = false;
      }
      index += 1;
      continue;
    }

    if (char === "-" && next === "-") {
      inLineComment = true;
      index += 2;
      continue;
    }

    if (char === "/" && next === "*") {
      inBlockComment = true;
      index += 2;
      continue;
    }

    if (char === "'") {
      inSingleQuote = true;
      index += 1;
      continue;
    }

    if (char === '"') {
      inDoubleQuote = true;
      index += 1;
      continue;
    }

    if (char === "$") {
      const match = source.slice(index).match(/^\$[A-Za-z_0-9]*\$/);
      if (match?.[0]) {
        dollarTag = match[0];
        index += dollarTag.length;
        continue;
      }
    }

    if (char === ";") {
      statements.push({
        text: source.slice(start, index + 1),
        startOffset: start,
        endOffset: index + 1
      });
      start = index + 1;
    }

    index += 1;
  }

  if (start < source.length) {
    statements.push({
      text: source.slice(start),
      startOffset: start,
      endOffset: source.length
    });
  }

  return statements;
}

function stripLeadingSqlComments(statement: string): string {
  let remaining = statement.trimStart();
  while (true) {
    if (remaining.startsWith("--")) {
      const newline = remaining.indexOf("\n");
      remaining = newline === -1 ? "" : remaining.slice(newline + 1).trimStart();
      continue;
    }
    if (remaining.startsWith("/*")) {
      const end = remaining.indexOf("*/");
      remaining = end === -1 ? "" : remaining.slice(end + 2).trimStart();
      continue;
    }
    break;
  }
  return remaining;
}

function cleanSqlIdentifier(raw: string): string {
  return raw.replace(/"/g, "").trim();
}

function extractSqlSymbolFromStatement(
  statement: string
): { name: string; type: SymbolType; signatureText: string } | null {
  const cleaned = stripLeadingSqlComments(statement);
  if (!cleaned) {
    return null;
  }

  const funcMatch = cleaned.match(
    /^CREATE\s+(?:OR\s+REPLACE\s+)?(FUNCTION|PROCEDURE)\s+((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)\s*\(([\s\S]*?)\)/i
  );
  if (funcMatch?.[1] && funcMatch[2]) {
    const kind = funcMatch[1].toUpperCase();
    const name = cleanSqlIdentifier(funcMatch[2]);
    const params = compactSignature(funcMatch[3] ?? "");
    const returnsMatch = cleaned.match(/\bRETURNS\s+([^\n;]+?)(?=\s+(?:LANGUAGE|AS|SECURITY|STABLE|IMMUTABLE|VOLATILE|\$\$)|$)/i);
    const securityDefiner = /\bSECURITY\s+DEFINER\b/i.test(cleaned) ? " SECURITY DEFINER" : "";
    const returnsClause = returnsMatch?.[1] ? ` RETURNS ${compactSignature(returnsMatch[1])}` : "";
    return {
      name,
      type: "function",
      signatureText: `CREATE ${kind} ${name}(${params})${returnsClause}${securityDefiner}`
    };
  }

  const tableMatch = cleaned.match(
    /^CREATE\s+(?:(?:GLOBAL|LOCAL)\s+)?(?:TEMP(?:ORARY)?\s+|UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)/i
  );
  if (tableMatch?.[1]) {
    const name = cleanSqlIdentifier(tableMatch[1]);
    return {
      name,
      type: "class",
      signatureText: `CREATE TABLE ${name}`
    };
  }

  const viewMatch = cleaned.match(
    /^CREATE\s+(?:OR\s+REPLACE\s+)?(MATERIALIZED\s+)?VIEW\s+(?:IF\s+NOT\s+EXISTS\s+)?((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)/i
  );
  if (viewMatch?.[2]) {
    const prefix = viewMatch[1] ? "MATERIALIZED VIEW" : "VIEW";
    const name = cleanSqlIdentifier(viewMatch[2]);
    return {
      name,
      type: "class",
      signatureText: `CREATE ${prefix} ${name}`
    };
  }

  const triggerMatch = cleaned.match(
    /^CREATE\s+(?:OR\s+REPLACE\s+)?(?:CONSTRAINT\s+)?TRIGGER\s+((?:"[^"]+"|[A-Za-z_][\w$]*))[\s\S]*?\bON\s+((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)/i
  );
  if (triggerMatch?.[1] && triggerMatch[2]) {
    const name = cleanSqlIdentifier(triggerMatch[1]);
    const table = cleanSqlIdentifier(triggerMatch[2]);
    const execMatch = cleaned.match(/\bEXECUTE\s+(?:FUNCTION|PROCEDURE)\s+((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)/i);
    const handler = execMatch?.[1] ? ` -> ${cleanSqlIdentifier(execMatch[1])}()` : "";
    return {
      name,
      type: "function",
      signatureText: `CREATE TRIGGER ${name} ON ${table}${handler}`
    };
  }

  const policyMatch = cleaned.match(
    /^CREATE\s+POLICY\s+("[^"]+"|[A-Za-z_][\w$]*)\s+ON\s+((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)/i
  );
  if (policyMatch?.[1] && policyMatch[2]) {
    const policyName = cleanSqlIdentifier(policyMatch[1]);
    const table = cleanSqlIdentifier(policyMatch[2]);
    const forMatch = cleaned.match(/\bFOR\s+(ALL|SELECT|INSERT|UPDATE|DELETE)\b/i);
    const action = forMatch?.[1] ? ` FOR ${forMatch[1].toUpperCase()}` : "";
    return {
      name: `policy:${policyName}`,
      type: "function",
      signatureText: `CREATE POLICY "${policyName}" ON ${table}${action}`
    };
  }

  const rlsMatch = cleaned.match(
    /^ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)\s+(ENABLE|FORCE)\s+ROW\s+LEVEL\s+SECURITY\b/i
  );
  if (rlsMatch?.[1] && rlsMatch[2]) {
    const table = cleanSqlIdentifier(rlsMatch[1]);
    return {
      name: `${table}.rls`,
      type: "method",
      signatureText: `ALTER TABLE ${table} ${rlsMatch[2].toUpperCase()} ROW LEVEL SECURITY`
    };
  }

  const indexMatch = cleaned.match(
    /^CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?((?:"[^"]+"|[A-Za-z_][\w$]*))\s+ON\s+(?:ONLY\s+)?((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)/i
  );
  if (indexMatch?.[1] && indexMatch[2]) {
    const name = cleanSqlIdentifier(indexMatch[1]);
    const table = cleanSqlIdentifier(indexMatch[2]);
    return {
      name,
      type: "method",
      signatureText: `CREATE INDEX ${name} ON ${table}`
    };
  }

  const cronMatch = cleaned.match(
    /\bcron\.schedule\s*\(\s*'([^']+)'\s*,\s*'([^']+)'/i
  );
  if (cronMatch?.[1]) {
    const jobName = cronMatch[1].trim();
    const schedule = cronMatch[2]?.trim() ?? "";
    return {
      name: `cron:${jobName}`,
      type: "function",
      signatureText: `cron.schedule('${jobName}', '${schedule}')`
    };
  }

  return null;
}

function offsetToLine(source: string, offset: number): number {
  let line = 1;
  for (let i = 0; i < offset && i < source.length; i += 1) {
    if (source[i] === "\n") {
      line += 1;
    }
  }
  return line;
}
