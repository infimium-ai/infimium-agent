import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

import { CodeParser } from "../src/indexer/code-parser.js";

const fixturesPath = join(dirname(fileURLToPath(import.meta.url)), "fixtures");

describe("CodeParser", () => {
  const parser = new CodeParser();

  it("parses TypeScript functions, arrow functions, and classes", () => {
    const symbols = parser.parseFile(join(fixturesPath, "sample.ts"));

    expect(symbols).toHaveLength(4);
    expect(symbols.map((symbol) => [symbol.name, symbol.type])).toEqual([
      ["createServer", "function"],
      ["loadConfigValue", "function"],
      ["runSearch", "arrow_function"],
      ["InfimiumService", "class"]
    ]);
    expect(symbols.every((symbol) => symbol.language === "typescript")).toBe(true);
    expect(symbols[0]?.lineStart).toBe(1);
    expect(symbols[0]?.bodyText).toContain("function createServer");
  });

  it("parses Python classes and methods", () => {
    const symbols = parser.parseFile(join(fixturesPath, "sample.py"));

    expect(symbols).toHaveLength(3);
    expect(symbols.map((symbol) => [symbol.name, symbol.type])).toEqual([
      ["InfimiumService", "class"],
      ["index_docs", "method"],
      ["query_docs", "method"]
    ]);
    expect(symbols.every((symbol) => symbol.language === "python")).toBe(true);
  });

  it("returns an empty list for unsupported files", () => {
    expect(parser.parseFile(join(fixturesPath, "sample.json"))).toEqual([]);
  });

  it("extracts Dart functions, classes, constructors, and methods", () => {
    const symbols = parser.parseFile(join(fixturesPath, "sample.dart"));

    expect(symbols.map((symbol) => symbol.name)).toEqual([
      "bootstrap",
      "NotificationService",
      "NotificationService",
      "initialize",
      "dispose"
    ]);
    expect(symbols.every((symbol) => symbol.language === "dart")).toBe(true);
    expect(symbols.find((symbol) => symbol.name === "initialize")?.signatureText).toContain(
      "Future<void> initialize()"
    );
  });

  it("returns an empty list for malformed TypeScript", () => {
    expect(() => parser.parseFile(join(fixturesPath, "malformed.ts"))).not.toThrow();
    expect(parser.parseFile(join(fixturesPath, "malformed.ts"))).toEqual([]);
  });

  it("parses C# classes, interfaces, structs, constructors, and methods", async () => {
    const symbols = await parser.parseFileAsync(join(fixturesPath, "sample.cs"));

    expect(symbols.map((symbol) => [symbol.name, symbol.type])).toEqual([
      ["IUserService", "class"],
      ["GetUser", "method"],
      ["UserService", "class"],
      ["UserService", "method"],
      ["GetUser", "method"],
      ["SaveUser", "method"],
      ["GetCount", "method"],
      ["User", "class"]
    ]);

    expect(symbols.every((symbol) => symbol.language === "csharp")).toBe(true);
  });

  it("parses PostgreSQL/Supabase SQL tables, SECURITY DEFINER RPCs, RLS policies, triggers, and pg_cron jobs", async () => {
    const tempDir = await mkdtemp(join(tmpdir(), "infimium-sql-parser-"));
    try {
      const sqlPath = join(tempDir, "012_wallet_rls.sql");
      await writeFile(
        sqlPath,
        [
          "-- Wallet migration",
          "CREATE TABLE IF NOT EXISTS public.wallets (",
          "  id uuid PRIMARY KEY,",
          "  balance numeric NOT NULL DEFAULT 0",
          ");",
          "",
          "ALTER TABLE public.wallets ENABLE ROW LEVEL SECURITY;",
          "",
          "CREATE POLICY \"users read own wallet\" ON public.wallets",
          "  FOR SELECT USING (auth.uid() = id);",
          "",
          "CREATE OR REPLACE FUNCTION public.credit_wallet(p_user uuid, p_amount numeric)",
          "RETURNS void",
          "LANGUAGE plpgsql",
          "SECURITY DEFINER",
          "AS $$",
          "BEGIN",
          "  UPDATE public.wallets SET balance = balance + p_amount WHERE id = p_user;",
          "END;",
          "$$;",
          "",
          "CREATE TRIGGER trg_wallet_audit AFTER UPDATE ON public.wallets",
          "  FOR EACH ROW EXECUTE FUNCTION public.log_wallet_change();",
          "",
          "SELECT cron.schedule('nightly-wallet-reconcile', '0 2 * * *', $$SELECT public.reconcile_wallets();$$);"
        ].join("\n"),
        "utf8"
      );

      const symbols = parser.parseFile(sqlPath);
      expect(symbols.every((symbol) => symbol.language === "sql")).toBe(true);
      expect(symbols.map((symbol) => symbol.name)).toEqual([
        "public.wallets",
        "public.wallets.rls",
        "policy:users read own wallet",
        "public.credit_wallet",
        "trg_wallet_audit",
        "cron:nightly-wallet-reconcile"
      ]);
      expect(symbols.find((symbol) => symbol.name === "public.credit_wallet")?.signatureText).toContain(
        "SECURITY DEFINER"
      );
      expect(symbols.find((symbol) => symbol.name === "policy:users read own wallet")?.signatureText).toContain(
        "FOR SELECT"
      );
    } finally {
      await rm(tempDir, { recursive: true, force: true });
    }
  });

  it("extracts Dart enums, mixins, extensions, and tolerates partial Dart 3 syntax errors", async () => {
    const tempDir = await mkdtemp(join(tmpdir(), "infimium-dart3-parser-"));
    try {
      const dartPath = join(tempDir, "wallet_refund_plan.dart");
      await writeFile(
        dartPath,
        [
          "enum RefundStatus { pending, completed }",
          "",
          "mixin RefundAuditMixin {",
          "  void logRefund() {}",
          "}",
          "",
          "extension StringSanitizer on String {",
          "  String cleanError() => trim();",
          "}",
          "",
          "class WalletRefundPlan with RefundAuditMixin {",
          "  final String id;",
          "  const WalletRefundPlan(this.id);",
          "  String describe() => switch (id) { '' => 'empty', _ => id };",
          "}"
        ].join("\n"),
        "utf8"
      );

      const symbols = parser.parseFile(dartPath);
      const names = symbols.map((symbol) => symbol.name);
      expect(names).toContain("RefundStatus");
      expect(names).toContain("RefundAuditMixin");
      expect(names).toContain("StringSanitizer");
      expect(names).toContain("WalletRefundPlan");
      expect(names).toContain("logRefund");
    } finally {
      await rm(tempDir, { recursive: true, force: true });
    }
  });

  it("extracts Supabase Edge Function Deno.serve handlers", async () => {
    const tempDir = await mkdtemp(join(tmpdir(), "infimium-edge-parser-"));
    try {
      const fnDir = join(tempDir, "supabase", "functions", "create-payment-order");
      await mkdir(fnDir, { recursive: true });
      const fnPath = join(fnDir, "index.ts");
      await writeFile(
        fnPath,
        [
          'import { createClient } from "npm:@supabase/supabase-js@2";',
          "Deno.serve(async (req: Request) => {",
          "  return new Response(JSON.stringify({ ok: true }));",
          "});"
        ].join("\n"),
        "utf8"
      );

      const symbols = parser.parseFile(fnPath);
      expect(symbols.map((symbol) => symbol.name)).toContain("edge:create-payment-order");
    } finally {
      await rm(tempDir, { recursive: true, force: true });
    }
  });

  it("parses Dart 3.8 null-aware collection and map elements without losing symbols", async () => {
    const tempDir = await mkdtemp(join(tmpdir(), "infimium-dart38-parser-"));
    try {
      const dartPath = join(tempDir, "chat_theme_preference.dart");
      await writeFile(
        dartPath,
        [
          "class ChatThemePreference {",
          "  final String themeId;",
          "  final int? bubbleAccentArgb;",
          "  const ChatThemePreference({required this.themeId, this.bubbleAccentArgb});",
          "",
          "  Map<String, dynamic> toJson() => {",
          "    'theme_id': themeId,",
          "    'bubble_accent_argb': ?bubbleAccentArgb,",
          "  };",
          "",
          "  List<String> toTags(String? extra) => [",
          "    themeId,",
          "    ?extra,",
          "  ];",
          "",
          "  String regexHint() => r'^[a-z]?$';",
          "}"
        ].join("\n"),
        "utf8"
      );

      const symbols = parser.parseFile(dartPath);
      const names = symbols.map((symbol) => symbol.name);
      expect(names).toEqual([
        "ChatThemePreference",
        "ChatThemePreference",
        "toJson",
        "toTags",
        "regexHint"
      ]);
      // Preserves exact original Dart 3.8 source in extracted bodyText
      expect(symbols.find((s) => s.name === "toJson")?.bodyText).toContain("?bubbleAccentArgb");
      expect(symbols.find((s) => s.name === "toTags")?.bodyText).toContain("?extra");
    } finally {
      await rm(tempDir, { recursive: true, force: true });
    }
  });
});
