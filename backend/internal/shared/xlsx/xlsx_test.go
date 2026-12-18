package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func TestWrite(t *testing.T) {
	body, err := Write([]int{10, 20}, []Row{{Bold: true, Cells: []any{"=1+1", nil, decimal.RequireFromString("-1234.5")}}, {Cells: []any{"a<b & \x01"}}})
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	var sheet string
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, _ := io.ReadAll(r)
		for d := xml.NewDecoder(bytes.NewReader(content)); ; {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(f.Name, err)
			}
		}
		if f.Name == "xl/worksheets/sheet1.xml" {
			sheet = string(content)
		}
	}
	for _, want := range []string{`<c r="A1" s="1" t="inlineStr"><is><t xml:space="preserve">=1+1</t>`, `<c r="C1" s="3"><v>-1234.5</v>`, `a&lt;b &amp; `} {
		if !strings.Contains(sheet, want) {
			t.Errorf("no %s in %s", want, sheet)
		}
	}
	if _, err := Write(nil, []Row{{Cells: []any{5}}}); err == nil {
		t.Error("an unknown type was written")
	}
}
