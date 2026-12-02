package organize

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeparateMedia(t *testing.T) {
	tmp := t.TempDir()
	org := filepath.Join(tmp, "organized")
	shots := filepath.Join(tmp, "screenshots")
	wa := filepath.Join(tmp, "whatsapp")

	writeTestJPEG(t, filepath.Join(org, "2020/09/Screenshot_20200926-121043_WhatsApp.jpg"), 1)
	_ = os.WriteFile(filepath.Join(org, "2020/09/Screenshot_20200926-121043_WhatsApp.jpg.xmp"), []byte("<xmp/>"), 0o644)
	writeTestJPEG(t, filepath.Join(org, "2018/07/IMG-20180707-WA0013.jpeg"), 2)
	writeTestJPEG(t, filepath.Join(org, "2021/01/normal.jpg"), 3)

	cat := "group_id\trole\tmatch_type\tconfidence\trel_path\tsize_bytes\twidth\theight\tsha256\tdhash\tbest_date\tdate_source\tdate_status\tcamera\tfilename_date\tpath_date\thas_xmp\treasons\n" +
		"G1\tMASTER\tmaster\t1\t2020/09/Screenshot_20200926-121043_WhatsApp.jpg\t10\t10\t10\ta\tb\t\t\t\t\t\t\ttrue\t\n" +
		"G2\tMASTER\tmaster\t1\t2018/07/IMG-20180707-WA0013.jpeg\t10\t10\t10\tc\td\t\t\t\t\t\t\tfalse\t\n" +
		"G3\tMASTER\tmaster\t1\t2021/01/normal.jpg\t10\t10\t10\te\tf\t\t\t\t\t\t\tfalse\t\n"
	_ = os.WriteFile(filepath.Join(org, "catalog.tsv"), []byte(cat), 0o644)

	st, err := SeparateMedia(SeparateOptions{
		OrganizedRoot:  org,
		ScreenshotsDir: shots,
		WhatsAppDir:    wa,
	})
	if err != nil {
		t.Fatalf("SeparateMedia failed: %v", err)
	}
	if st.MovedScreenshots != 1 || st.MovedWhatsApp != 1 || st.MovedXMPs != 1 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(shots, "2020/09/Screenshot_20200926-121043_WhatsApp.jpg.xmp")); err != nil {
		t.Errorf("missing moved screenshot xmp: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wa, "2018/07/IMG-20180707-WA0013.jpeg")); err != nil {
		t.Errorf("missing moved whatsapp jpeg: %v", err)
	}
	if _, err := os.Stat(filepath.Join(org, "2021/01/normal.jpg")); err != nil {
		t.Errorf("normal.jpg should stay in organized: %v", err)
	}

	catBytes, _ := os.ReadFile(filepath.Join(org, "catalog.tsv"))
	if strings.Contains(string(catBytes), "Screenshot_") || strings.Contains(string(catBytes), "WA0013") {
		t.Errorf("catalog.tsv still contains moved entries:\n%s", string(catBytes))
	}
	if !strings.Contains(string(catBytes), "2021/01/normal.jpg") {
		t.Errorf("catalog.tsv missing normal.jpg")
	}
}
