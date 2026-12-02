package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeStdioSearchAndStats(t *testing.T) {
	tmp := t.TempDir()
	cat := "group_id\trole\tmatch_type\tconfidence\trel_path\tsize_bytes\twidth\theight\tsha256\tdhash\tbest_date\tdate_source\tdate_status\tcamera\tfilename_date\tpath_date\thas_xmp\treasons\n" +
		"G1\tMASTER\tmaster\t1.000\t2020/05/dl.jpg\t1000\t800\t600\taaa\tbbb\t2020-05-01 12:00:00\texif_original\tok\tPixel 4\t\t\ttrue\t\n" +
		"G2\tMASTER\tmaster\t1.000\t2023/12/belo.jpg\t2000\t4000\t3000\tccc\tddd\t2023-12-25 18:00:00\texif_original\tok\tCanon\t\t\ttrue\t\n"
	tri := "rel_path\tcategory\tfocus\trotation_needed\tquality\tsharpness_var\ttags\treason\n" +
		"2020/05/dl.jpg\tinfo\tsharp\t0\t3\t120.0\tAI|Category|Info\tOntario driver's license for Scott\n" +
		"2023/12/belo.jpg\tphoto\tsharp\t0\t5\t300.0\tAI|Highlight,AI|Quality|5\tFamily Christmas dinner in Belo Horizonte\n"

	if err := os.MkdirAll(filepath.Join(tmp, "2023/12"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "2023/12/belo.jpg.xmp"), []byte(`<rdf:Description><lr:hierarchicalSubject><rdf:Bag><rdf:li>Album|-Sea- Rock Trial</rdf:li></rdf:Bag></lr:hierarchicalSubject></rdf:Description>`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(tmp, "catalog.tsv"), []byte(cat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "triage.tsv"), []byte(tri), 0o644); err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_photos","arguments":{"query":"driver license","category":"info"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_photos","arguments":{"query":"rock trial"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"library_stats","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeStdio(tmp, strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d:\n%s", len(lines), out.String())
	}

	var xmpSearchResp rpcResp
	if err := json.Unmarshal([]byte(lines[3]), &xmpSearchResp); err != nil {
		t.Fatal(err)
	}
	rawXMP, _ := json.Marshal(xmpSearchResp.Result)
	if !strings.Contains(string(rawXMP), "2023/12/belo.jpg") {
		t.Errorf("XMP album search response missing belo.jpg: %s", string(rawXMP))
	}

	var searchResp rpcResp
	if err := json.Unmarshal([]byte(lines[2]), &searchResp); err != nil {
		t.Fatal(err)
	}
	rawSearch, _ := json.Marshal(searchResp.Result)
	if !strings.Contains(string(rawSearch), "2020/05/dl.jpg") {
		t.Errorf("search response missing dl.jpg: %s", string(rawSearch))
	}
	if strings.Contains(string(rawSearch), "belo.jpg") {
		t.Errorf("search response should not include belo.jpg: %s", string(rawSearch))
	}
}
