// RL-FR-29, SD-04: the SDK conforms to the versioned OpenAPI document (Master §17.2: SDKs are
// generated or validated from OpenAPI). Every OpenAPI operation is covered by the client or excluded
// with a reason; every interface field in src/types.ts exists in its schema (internal/api/openapi.yaml
// components, or schemas/result/campaign-result.v1.schema.json) with a compatible type, the same
// required-ness and the same enum values. src/types.ts is read with the TypeScript parser.
import { readFileSync } from "node:fs";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import { COVERED } from "../src/index.js";

type Schema = Record<string, any>;
const read = (p: string) => readFileSync(new URL(p, import.meta.url), "utf8");
const OPENAPI = parse(read("../../../internal/api/openapi.yaml")) as Schema;
const RESULT = JSON.parse(read("../../../schemas/result/campaign-result.v1.schema.json")) as Schema;

const ADMIN = "project and installation administration; done through the CLI or the web UI";
const VIEW = "read view not wrapped by this client; use the REST API, CLI or web UI";
const EXCLUDED: Record<string, string> = {
  "get /capabilities": ADMIN,
  "get /worker-pools": ADMIN,
  "get /projects": ADMIN,
  "post /projects": ADMIN,
  "get /projects/{project}": ADMIN,
  "get /projects/{project}/members": ADMIN,
  "put /projects/{project}/members/{subject}": ADMIN,
  "delete /projects/{project}/members/{subject}": ADMIN,
  "get /tokens": ADMIN,
  "delete /tokens/{principal}": ADMIN,
  "post /projects/{project}/tokens": "token creation returns a secret once; done through the CLI or web UI by an administrator",
  "get /projects/{project}/policies": ADMIN,
  "get /projects/{project}/sources": ADMIN,
  "post /projects/{project}/integrations": ADMIN,
  "get /projects/{project}/releases": VIEW,
  "get /projects/{project}/releases/{release}": VIEW,
  "post /projects/{project}/campaigns/{campaign}/artifacts:delete": "retention administration; done through the CLI or the web UI",
  "put /projects/{project}/campaigns/{campaign}/legal-hold": "retention administration; done through the CLI or the web UI",
  "get /projects/{project}/campaigns/{campaign}/candidates/{candidate}/steps": VIEW,
  "get /projects/{project}/campaigns/{campaign}/candidates/{candidate}/recovery": VIEW,
  "get /projects/{project}/campaigns/{campaign}/candidates/{candidate}/evidence": VIEW,
  "get /projects/{project}/campaigns/{campaign}/evidence/{digest}": VIEW,
  "post /projects/{project}/campaigns/{campaign}/candidates/{candidate}/bundle": "bundles are exported by the campaign pipeline; the SDK downloads them",
  "get /projects/{project}/bundles/{bundle}/manifest": VIEW,
  "post /projects/{project}/bundles/{bundle}/replay": "stored-bundle replay is offered by the CLI, MCP replay_plan and the web UI; the SDK replays uploaded bundles",
  "post /webhooks/{project}/{integration}": "called by GitHub or GitLab with a signed payload, not by SDK users",
};

// SDK type -> [document, schema name]; null is the result document root.
const SCHEMAS: Record<string, ["openapi" | "result", string | null]> = {
  Campaign: ["openapi", "Campaign"],
  Summary: ["openapi", "Summary"],
  Gate: ["openapi", "Gate"],
  Approvable: ["openapi", "Approvable"],
  MissingInput: ["openapi", "MissingInput"],
  Problem: ["openapi", "Problem"],
  ServiceToken: ["openapi", "ServiceToken"],
  Event: ["openapi", "Event"],
  Page: ["openapi", "Page"],
  Result: ["result", null],
  Candidate: ["result", "candidate"],
  Recovery: ["result", "recovery"],
  Run: ["result", "run"],
  Trial: ["result", "trial"],
  Coverage: ["result", "coverage"],
};

const src = ts.createSourceFile("types.ts", read("../src/types.ts"), ts.ScriptTarget.ES2022, true);
const interfaces = new Map<string, ts.InterfaceDeclaration>();
const aliases = new Map<string, ts.TypeAliasDeclaration>();
src.forEachChild((n) => {
  if (ts.isInterfaceDeclaration(n)) interfaces.set(n.name.text, n);
  if (ts.isTypeAliasDeclaration(n)) aliases.set(n.name.text, n);
});

function resolve(s: Schema, doc: "openapi" | "result"): [Schema, "openapi" | "result"] {
  while (s && typeof s.$ref === "string") {
    let ref: string = s.$ref;
    if (ref.startsWith(RESULT.$id)) [doc, ref] = ["result", ref.slice(RESULT.$id.length) || "#"];
    let node: any = doc === "result" ? RESULT : OPENAPI;
    for (const part of ref.replace(/^#\/?/, "").split("/").filter(Boolean)) node = node[part];
    s = node;
  }
  return [s, doc];
}

interface Kinds { kinds: Set<string>; values?: Set<string> }
function schemaKinds(s: Schema): Kinds {
  if (s.enum) return { kinds: new Set(["enum"]), values: new Set(s.enum) };
  if ("const" in s) return { kinds: new Set(["enum"]), values: new Set([s.const]) };
  if (s.type === undefined) return { kinds: new Set([s.properties ? "object" : "any"]) };
  return { kinds: new Set(Array.isArray(s.type) ? s.type : [s.type]) };
}

function sdkKinds(t: ts.TypeNode): Kinds {
  const out: Kinds = { kinds: new Set() };
  const add = (k: Kinds) => {
    k.kinds.forEach((x) => out.kinds.add(x));
    if (k.values) out.values = new Set([...(out.values ?? []), ...k.values]);
  };
  switch (t.kind) {
    case ts.SyntaxKind.StringKeyword: return { kinds: new Set(["string"]) };
    case ts.SyntaxKind.NumberKeyword: return { kinds: new Set(["number"]) };
    case ts.SyntaxKind.BooleanKeyword: return { kinds: new Set(["boolean"]) };
    case ts.SyntaxKind.UnknownKeyword:
    case ts.SyntaxKind.AnyKeyword: return { kinds: new Set(["any"]) };
  }
  if (ts.isLiteralTypeNode(t)) {
    if (t.literal.kind === ts.SyntaxKind.NullKeyword) return { kinds: new Set(["null"]) };
    if (ts.isStringLiteral(t.literal)) return { kinds: new Set(["enum"]), values: new Set([t.literal.text]) };
  }
  if (ts.isUnionTypeNode(t)) {
    t.types.forEach((x) => add(sdkKinds(x)));
    return out;
  }
  if (ts.isArrayTypeNode(t)) return { kinds: new Set(["array"]) };
  if (ts.isTypeLiteralNode(t)) return { kinds: new Set(["object"]) };
  if (ts.isTypeReferenceNode(t)) {
    const name = t.typeName.getText(src);
    const alias = aliases.get(name);
    if (alias) return sdkKinds(alias.type);
    if (name === "Record" || interfaces.has(name)) return { kinds: new Set(["object"]) };
    if (name === "Array" || name === "ReadonlyArray") return { kinds: new Set(["array"]) };
  }
  return { kinds: new Set(["any"]) };
}

function compatible(field: string, t: ts.TypeNode, schema: Schema, doc: "openapi" | "result"): string[] {
  const [s, d] = resolve(schema, doc);
  const sk = schemaKinds(s);
  const k = sdkKinds(t);
  if (k.kinds.has("any") || sk.kinds.has("any")) return [];
  const errs: string[] = [];
  if (k.kinds.has("null") !== sk.kinds.has("null")) errs.push(`${field}: nullability differs`);
  const a = [...k.kinds].filter((x) => x !== "null").sort().join(",");
  const b = [...sk.kinds].filter((x) => x !== "null").sort().join(",");
  if (a === "enum") {
    const sv = [...(sk.values ?? [])].sort().join(",");
    const v = [...(k.values ?? [])].sort().join(",");
    if (b !== "enum" || v !== sv) errs.push(`${field}: enum differs (sdk [${v}], schema [${sv}])`);
  } else if (!(a === b || (a === "string" && b === "enum") || (a === "number" && b === "integer"))) {
    errs.push(`${field}: type differs (sdk ${a}, schema ${b})`);
  }
  if (ts.isArrayTypeNode(t) && b === "array" && s.items) errs.push(...compatible(`${field}[]`, t.elementType, s.items, d));
  if (ts.isTypeLiteralNode(t)) errs.push(...members(field + ".", t.members, s, d));
  return errs;
}

function members(prefix: string, ms: ts.NodeArray<ts.TypeElement>, schema: Schema, doc: "openapi" | "result"): string[] {
  const [s, d] = resolve(schema, doc);
  const props: Schema = s.properties ?? {};
  const required = new Set<string>(s.required ?? []);
  const errs: string[] = [];
  const sdkRequired = new Set<string>();
  for (const m of ms) {
    if (!ts.isPropertySignature(m) || !m.type) continue;
    const name = m.name.getText(src).replace(/^"|"$/g, "");
    if (!m.questionToken) sdkRequired.add(name);
    if (!(name in props)) {
      errs.push(`${prefix}${name}: not in the schema`);
      continue;
    }
    errs.push(...compatible(prefix + name, m.type, props[name], d));
  }
  for (const f of required) if (!sdkRequired.has(f)) errs.push(`${prefix}${f}: required by the schema but optional or missing in the SDK`);
  for (const f of sdkRequired) if (!required.has(f)) errs.push(`${prefix}${f}: required in the SDK but optional in the schema`);
  return errs;
}

describe("OpenAPI conformance (RL-FR-29, SD-04)", () => {
  it("covers or explicitly excludes every OpenAPI operation", () => {
    const ops = new Set(Object.entries(OPENAPI.paths as Record<string, Record<string, unknown>>)
      .flatMap(([p, item]) => Object.keys(item).filter((m) => ["get", "post", "put", "delete", "patch"].includes(m)).map((m) => `${m} ${p}`)));
    const covered = new Set(COVERED.map(([m, p]) => `${m} ${p}`));
    expect([...covered].filter((o) => !ops.has(o)), "client targets operations absent from OpenAPI").toEqual([]);
    expect(Object.keys(EXCLUDED).filter((o) => !ops.has(o)), "stale exclusions").toEqual([]);
    expect([...covered].filter((o) => o in EXCLUDED), "covered and excluded").toEqual([]);
    expect([...ops].filter((o) => !covered.has(o) && !(o in EXCLUDED)), "neither covered nor excluded").toEqual([]);
  });

  it("maps every exported interface of src/types.ts to a schema", () => {
    expect([...interfaces.keys()].sort()).toEqual(Object.keys(SCHEMAS).sort());
  });

  for (const [name, [doc, key]] of Object.entries(SCHEMAS)) {
    it(`${name} matches its schema`, () => {
      const decl = interfaces.get(name);
      expect(decl, name).toBeDefined();
      const schema = doc === "result" ? (key === null ? RESULT : RESULT.$defs[key]) : OPENAPI.components.schemas[key!];
      expect(schema, `${doc} schema ${key}`).toBeDefined();
      expect(members("", decl!.members, schema, doc)).toEqual([]);
    });
  }

  it("keeps the result gate and the OpenAPI Gate identical", () => {
    expect(RESULT.$defs.gate.required).toEqual(OPENAPI.components.schemas.Gate.required);
    expect(RESULT.$defs.gate.properties).toEqual(OPENAPI.components.schemas.Gate.properties);
  });
});
