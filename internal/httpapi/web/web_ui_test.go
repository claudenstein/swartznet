package web

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestFragmentRendering runs the pure highlight helpers in node (skipped when
// node is absent). Bleve pre-escapes fragments, so the UI must decode them once
// and show exactly one <mark>; escaping again showed "don&#39;t" to users.
func TestFragmentRendering(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	util, err := filepath.Abs("static/util.js")
	if err != nil {
		t.Fatal(err)
	}
	script := `
import { fragmentParts, decodeEntities } from '` + (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(util), "/")}).String() + `';
const parts = fragmentParts("don&#39;t &amp; <mark>x</mark> &lt;b&gt;bold&lt;/b&gt; &quot;q&quot; &#x41;");
const text = parts.map(p => p.text).join('');
const marks = parts.filter(p => p.mark).map(p => p.text);
const fail = (m) => { console.error(m); process.exit(1); };
if (text !== "don't & x <b>bold</b> \"q\" A") fail('text = ' + JSON.stringify(text));
if (marks.length !== 1 || marks[0] !== 'x') fail('marks = ' + JSON.stringify(marks));
// A literal tag in the document arrives escaped and must stay text.
const esc = fragmentParts("&lt;mark&gt;not a tag&lt;/mark&gt;");
if (esc.some(p => p.mark) || esc.map(p => p.text).join('') !== '<mark>not a tag</mark>') fail('escaped mark became markup');
if (decodeEntities('&bogus; &#99999999999;') !== '&bogus; &#99999999999;') fail('unknown entity altered');
`
	dir := t.TempDir()
	f := filepath.Join(dir, "t.mjs")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, f).CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// The daemon's CSP (default-src 'self') blocks inline style attributes and
// scripts, which silently break a page: keep them out of the shipped UI.
func TestNoInlineStyleOrScript(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	h := string(html)
	if strings.Contains(h, " style=") || strings.Contains(h, "<style") || strings.Contains(h, "onclick=") {
		t.Error("index.html has inline style or handlers")
	}
	for _, m := range strings.Split(h, "<script")[1:] {
		if !strings.Contains(strings.SplitN(m, ">", 2)[0], "src=") {
			t.Error("inline <script> in index.html")
		}
	}
	err = filepath.Walk("static", func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".js") {
			return err
		}
		b, _ := os.ReadFile(p)
		src := string(b)
		// setAttribute('style') and a {style: '...'} attribute are blocked by CSP;
		// CSSOM writes (el.style.width = ...) are allowed.
		for _, bad := range []string{"style: '", "style: `", "style: \"", "setAttribute('style'", "style=\""} {
			if strings.Contains(src, bad) {
				t.Errorf("%s uses an inline style attribute (%s)", p, bad)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
