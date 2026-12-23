package extractors

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// buildStoredZip assembles a zip archive with the given entries
// using Method: Store, so building the multi-MiB bomb payloads
// below doesn't burn test time deflating them. The extractors'
// per-entry readers behave identically either way — the point is
// that the DECOMPRESSED entry stream handed to the XML/HTML
// parsers is bounded, regardless of how the entry was packed.
func buildStoredZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// shrinkDocBudgets lowers the production decompression/output budgets for
// one test so a bomb only needs a couple of MiB to cross them (the race
// detector makes a 64 MiB stream take ~10 s per format). The guarantee under
// test is unchanged: the extractor reads the production variable, so crossing
// it must be bounded. Callers must NOT use t.Parallel (the vars are global).
func shrinkDocBudgets(t *testing.T, textBytes int64) {
	t.Helper()
	oldText, oldTotal := maxDocTextBytes, maxEpubTotalDecompress
	maxDocTextBytes, maxEpubTotalDecompress = textBytes, 4*textBytes
	t.Cleanup(func() { maxDocTextBytes, maxEpubTotalDecompress = oldText, oldTotal })
}

func zipDocCases(body string) []struct {
	name, entry, body string
	ex                Extractor
} {
	return []struct {
		name, entry, body string
		ex                Extractor
	}{
		{"docx", "word/document.xml", `<?xml version="1.0"?><document><body><p><t>` + body + `</t></p></body></document>`, NewDOCXExtractor()},
		{"odt", "content.xml", `<?xml version="1.0"?><office><body><text><p>` + body + `</p></text></body></office>`, NewODTExtractor()},
		{"epub", "OEBPS/ch1.xhtml", `<html><body><p>` + body + `</p></body></html>`, NewEPUBExtractor()},
	}
}

// TestZipDocExtractorsBoundDecompressedEntryStream is the
// regression test for the decompression-bomb finding: every
// ZIP-container document extractor must wrap the zip-entry reader
// in io.LimitReader before handing it to the XML/HTML parser.
// Without the limit a single oversized text node buffers the whole
// decompressed body inside one Token()/Next() call — here that
// would surface as the full bomb-sized text coming back as chunks.
//
// Each body is WELL-FORMED, so an unbounded path succeeds and returns
// the whole bomb. Bounded, the XML walkers fail closed with a truncated
// -stream decode error (the entry is cut mid text node) and the EPUB/HTML
// tokenizer truncates gracefully. Any OTHER error (bad zip, wrong entry
// name) fails the test, and a positive control with the same builder and a
// small body proves the harness itself extracts.
func TestZipDocExtractorsBoundDecompressedEntryStream(t *testing.T) {
	const budget = 2 << 20
	shrinkDocBudgets(t, budget)

	// Positive control first: same builder, tiny body, must extract.
	for _, tc := range zipDocCases("hello") {
		data := buildStoredZip(t, map[string]string{tc.entry: tc.body})
		chunks, err := tc.ex.Extract(bytes.NewReader(data), 0)
		if err != nil || len(chunks) == 0 || !strings.Contains(chunks[0].Text, "hello") {
			t.Fatalf("%s control: chunks=%v err=%v, want text %q", tc.name, chunks, err, "hello")
		}
	}

	bomb := strings.Repeat("a", budget+256<<10)
	for _, tc := range zipDocCases(bomb) {
		t.Run(tc.name, func(t *testing.T) {
			data := buildStoredZip(t, map[string]string{tc.entry: tc.body})
			chunks, err := tc.ex.Extract(bytes.NewReader(data), 0)
			if err != nil {
				if !strings.Contains(err.Error(), "xml decode") {
					t.Fatalf("%s: error %q is not the fail-closed truncation error", tc.name, err)
				}
				return
			}
			var total int
			for _, c := range chunks {
				total += len(c.Text)
			}
			if int64(total) > maxDocTextBytes {
				t.Fatalf("%s: extracted %d bytes of text, exceeds the %d output budget — decompressed entry stream is unbounded",
					tc.name, total, maxDocTextBytes)
			}
		})
	}
}

// TestXMLNestingBombRejected: a deflated body of nothing but nested start
// tags never grows the output, so only the depth guard stops encoding/xml
// from keeping one stack entry per element (~0.5 GiB per 16 MiB of "<a>").
func TestXMLNestingBombRejected(t *testing.T) {
	deep := strings.Repeat("<a>", 200000) // ~600 KiB, far past maxXMLDepth
	ok := strings.Repeat("<a>", 50) + "<p><t>fine</t></p>" + strings.Repeat("</a>", 50)
	cases := []struct{ name, entry, pre, post string }{
		{"docx", "word/document.xml", "<document><body>", "</body></document>"},
		{"odt", "content.xml", "<office><body><text>", "</text></body></office>"},
	}
	for _, c := range cases {
		ex := map[string]Extractor{"docx": NewDOCXExtractor(), "odt": NewODTExtractor()}[c.name]
		bad := buildDeflateZip(t, c.entry, c.pre+deep+c.post)
		if _, err := ex.Extract(bytes.NewReader(bad), 0); err == nil || !strings.Contains(err.Error(), "nesting") {
			t.Errorf("%s: deep nesting err = %v, want nesting error", c.name, err)
		}
		good := buildDeflateZip(t, c.entry, c.pre+ok+c.post)
		chunks, err := ex.Extract(bytes.NewReader(good), 0)
		if err != nil || len(chunks) == 0 {
			t.Errorf("%s: legitimate depth control: chunks=%d err=%v", c.name, len(chunks), err)
		}
	}
}

func buildDeflateZip(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(body))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
