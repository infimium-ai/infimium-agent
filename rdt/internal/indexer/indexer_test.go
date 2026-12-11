package indexer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecodeSourceTextAndWindowRoundTrip(t *testing.T) {
	// UTF-8 BOM
	utf8BOM := append([]byte{0xEF, 0xBB, 0xBF}, []byte("const x = 1;\n")...)
	dec, err := DecodeSourceText(utf8BOM)
	if err != nil || dec.Encoding != "utf-8" || dec.Text != "const x = 1;\n" {
		t.Fatalf("unexpected UTF-8 BOM decode: %+v err=%v", dec, err)
	}

	// UTF-16LE BOM
	utf16LE := []byte{0xFF, 0xFE, 'h', 0, 'i', 0}
	dec16, err := DecodeSourceText(utf16LE)
	if err != nil || dec16.Encoding != "utf-16le" || dec16.Text != "hi" {
		t.Fatalf("unexpected UTF-16LE decode: %+v err=%v", dec16, err)
	}

	// Invalid UTF-8 rejected strictly
	if _, err := DecodeSourceText([]byte{0x80, 0xFF, 0xFE}); err == nil {
		t.Fatal("expected invalid UTF-8 to fail")
	}

	// Lossless window round-trip
	orig := "line1\r\nline2\nline3"
	enc := EncodeSourceWindow(orig)
	back, err := DecodeSourceWindow(enc)
	if err != nil || back != orig {
		t.Fatalf("window round-trip mismatch: got %q want %q err=%v", back, orig, err)
	}
}

func TestParseSQLEvidenceWithRealPgQuery(t *testing.T) {
	sqlSrc := `
CREATE TABLE public.orders (
  id uuid PRIMARY KEY,
  user_id uuid NOT NULL,
  status text NOT NULL
);

ALTER TABLE public.orders ENABLE ROW LEVEL SECURITY;

CREATE POLICY "orders_owner_select" ON public.orders
  FOR SELECT TO authenticated
  USING (auth.uid() = user_id);

CREATE OR REPLACE FUNCTION public.cancel_order(p_order_id uuid)
RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
AS $$
BEGIN
  UPDATE public.orders SET status = 'cancelled' WHERE id = p_order_id;
END;
$$;
`
	res := ParseSQLEvidence(sqlSrc)
	if res.State != "parsed" {
		t.Fatalf("expected parsed state, got %s (%+v)", res.State, res)
	}
	foundRLS, foundPolicy, foundFn := false, false, false
	for _, d := range res.Declarations {
		switch d.Kind {
		case "row-security":
			if d.Relation != nil && d.Relation.Name == "orders" && d.Operation == "AT_EnableRowSecurity" {
				foundRLS = true
			}
		case "policy":
			if d.Name == "orders_owner_select" && d.Relation != nil && d.Relation.Name == "orders" && d.Command == "select" {
				foundPolicy = true
			}
		case "function":
			if len(d.QualifiedName) > 0 && d.QualifiedName[len(d.QualifiedName)-1] == "cancel_order" {
				foundFn = true
			}
		}
	}
	if !foundRLS || !foundPolicy || !foundFn {
		t.Fatalf("missing expected SQL declarations: rls=%v policy=%v fn=%v decls=%+v",
			foundRLS, foundPolicy, foundFn, res.Declarations)
	}
}

func TestCodeParserAndHTTPRoutes(t *testing.T) {
	dir := t.TempDir()
	tsFile := filepath.Join(dir, "routes.ts")
	tsCode := `import { Router } from 'express';

export class OrderController {
  async createOrder(req: any, res: any) {
    return validateOrder(req.body);
  }
}

export function validateOrder(body: any) {
  return Boolean(body);
}

app.post('/api/orders', (req, res) => {});
`
	if err := os.WriteFile(tsFile, []byte(tsCode), 0o644); err != nil {
		t.Fatalf("write ts: %v", err)
	}
	parser := NewCodeParser()
	syms := parser.ParseFile(tsFile)
	if len(syms) < 2 {
		t.Fatalf("expected at least 2 symbols, got %d: %+v", len(syms), syms)
	}
	routes := ExtractHTTPRoutes(tsCode, tsFile, syms)
	if len(routes) != 1 || routes[0].Method != "POST" || routes[0].Path != "/api/orders" {
		t.Fatalf("unexpected routes: %+v", routes)
	}

	// Dart parsing
	dartFile := filepath.Join(dir, "order_view.dart")
	dartCode := `class OrderView {
  Future<void> copyOrderId() async {
    await Clipboard.setData(ClipboardData(text: orderId));
  }
}
`
	if err := os.WriteFile(dartFile, []byte(dartCode), 0o644); err != nil {
		t.Fatalf("write dart: %v", err)
	}
	dartSyms := parser.ParseFile(dartFile)
	hasCopy := false
	for _, s := range dartSyms {
		if strings.Contains(s.Name, "copyOrderId") {
			hasCopy = true
		}
	}
	if !hasCopy {
		t.Fatalf("expected Dart copyOrderId symbol, got %+v", dartSyms)
	}
}
