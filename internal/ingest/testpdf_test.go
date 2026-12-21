package ingest

import (
	"bytes"
	"fmt"
	"strings"
)

// buildPDF writes a minimal valid PDF, so the tests need no binary fixtures.
// Each page is a list of text lines in Helvetica (WinAnsi: Latin text only);
// a nil page is an image-only page, like a scan without a text layer.
func buildPDF(pages [][]string) []byte {
	var objs []string
	add := func(s string) int { objs = append(objs, s); return len(objs) }
	add("") // 1: catalog, filled in below
	add("") // 2: page tree, filled in below
	font := add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	img := add("<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream")

	escape := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`)
	var kids []string
	for _, lines := range pages {
		content := "q 100 0 0 100 72 600 cm /Im1 Do Q"
		if lines != nil {
			var b strings.Builder
			b.WriteString("BT /F1 10 Tf 72 740 Td 12 TL\n")
			for _, l := range lines {
				fmt.Fprintf(&b, "(%s) Tj T*\n", escape.Replace(l))
			}
			b.WriteString("ET")
			content = b.String()
		}
		c := add(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
		p := add(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] "+
			"/Resources << /Font << /F1 %d 0 R >> /XObject << /Im1 %d 0 R >> >> /Contents %d 0 R >>", font, img, c))
		kids = append(kids, fmt.Sprintf("%d 0 R", p))
	}
	objs[0] = "<< /Type /Catalog /Pages 2 0 R >>"
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(kids))

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return buf.Bytes()
}

// twoPagePDF is the fixture most tests use.
func twoPagePDF() []byte {
	return buildPDF([][]string{
		{"Retry policy", "Retries stop after five attempts."},
		{"Backoff", "The backoff between retries is exponential."},
	})
}
