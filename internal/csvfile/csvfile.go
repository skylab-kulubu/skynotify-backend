// Package csvfile writes a CSV download a page of rows at a time: UTF-8 with
// a byte order mark, semicolons and CRLF, as Excel opens it on a Turkish
// system. Every cell is quoted, and a cell a spreadsheet would read as a
// formula is written as text.
package csvfile

import (
	"bytes"
	"io"
	"strings"
	"time"
	"unicode"
)

// ContentType is the media type of a file.
const ContentType = "text/csv; charset=utf-8"

const (
	bom       = "\xef\xbb\xbf"
	separator = ';'
	lineEnd   = "\r\n"
)

// Page returns the next rows of a file, none once there are no more.
type Page func() ([][]string, error)

// Open reads the first page, so that a failure is known before anything of the
// file is sent, and returns the file: header, then every page's rows. Reading
// it asks for the next page only once the last one is read, so it holds one
// page. A later page's failure is Read's error, never a file that ends early
// as if it were whole.
func Open(header []string, next Page) (io.Reader, error) {
	f := &file{next: next}
	f.buf.WriteString(bom)
	f.write(header)
	if err := f.fill(); err != nil && err != io.EOF {
		return nil, err
	}
	return f, nil
}

type file struct {
	next Page
	buf  bytes.Buffer
	err  error
}

func (f *file) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if f.buf.Len() == 0 {
		if err := f.fill(); err != nil {
			return 0, err
		}
	}
	return f.buf.Read(p)
}

// fill writes the next page to buf, or returns how the file ended.
func (f *file) fill() error {
	if f.err != nil {
		return f.err
	}
	rows, err := f.next()
	if err == nil && len(rows) == 0 {
		err = io.EOF
	}
	if err != nil {
		f.err = err
		return err
	}
	for _, row := range rows {
		f.write(row)
	}
	return nil
}

func (f *file) write(row []string) {
	for i, cell := range row {
		if i > 0 {
			f.buf.WriteByte(separator)
		}
		// Quoted whatever it holds: a program that splits at commas must not
		// find a new cell, and a formula in it, inside this one.
		f.buf.WriteByte('"')
		f.buf.WriteString(strings.ReplaceAll(asText(cell), `"`, `""`))
		f.buf.WriteByte('"')
	}
	f.buf.WriteString(lineEnd)
}

// asText keeps a spreadsheet from reading cell as a formula: one that starts
// with = + - @ (their full-width forms too), after any blanks, or with a tab
// or a line break gets a leading apostrophe (OWASP, CSV injection).
func asText(cell string) string {
	if cell == "" {
		return cell
	}
	start := strings.TrimLeftFunc(cell, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	if strings.ContainsRune("\t\r\n", rune(cell[0])) || strings.IndexAny(start, "=+-@＝＋－＠") == 0 {
		return "'" + cell
	}
	return cell
}

// Time is t as a cell: Istanbul's date and minute, 26.11.2026 14:05.
func Time(t time.Time, zone *time.Location) string {
	return t.In(zone).Format("02.01.2006 15:04")
}
