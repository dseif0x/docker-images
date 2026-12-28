package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuantity(t *testing.T) {
	for in, want := range map[string]float64{"12": 12, "250m": 0.25, "7710574852n": 7.710574852, "31983892Ki": 31983892 * 1024, "2Gi": 2 << 30, "1500M": 1.5e9} {
		got, err := quantity(in)
		if err != nil || got < want*0.999999 || got > want*1.000001 {
			t.Errorf("quantity(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := quantity("abc"); err == nil {
		t.Error("quantity(abc) passed")
	}
}

func TestBuild(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.svg", "<svg/>")
	write("links.json", `{"disk":"/","disk_label":"RAID","groups":[{"name":"Media <b>","links":[{"name":"A&B","href":"https://a.example/","icon":"a.svg"},{"name":"bad","href":"javascript:alert(1)","icon":"a.svg"}]}]}`)
	page, cfg, err := build(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := string(page)
	for _, want := range []string{"<title>Home</title>", "Media &lt;b&gt;", "A&amp;B", `href="https://a.example/"`, `src="data:image/svg&#43;xml;base64,PHN2Zy8&#43;"`, "<span>RAID</span>"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(s, "javascript:alert") {
		t.Error("a javascript: link got into the page")
	}
	if cfg.Disk != "/" {
		t.Errorf("disk = %q", cfg.Disk)
	}
	if d, err := disk("/"); err != nil || d.Total <= 0 || d.Used > d.Total || d.Percent < 0 || d.Percent > 100 {
		t.Errorf("disk(/) = %+v, %v", d, err)
	}

	// An icon outside the folder or missing is an error, not a broken page.
	write("links.json", `{"groups":[{"name":"x","links":[{"name":"A","href":"https://a/","icon":"../a.svg"}]}]}`)
	if _, _, err := build(dir); err == nil {
		t.Error("an icon path with ../ passed")
	}
	write("links.json", `{"groups":[{"name":"x","links":[{"name":"A","href":"https://a/","icon":"none.svg"}]}]}`)
	if _, _, err := build(dir); err == nil {
		t.Error("a missing icon passed")
	}
}
