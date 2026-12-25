// Package csvfile writes a CSV download a page of rows at a time: UTF-8 with
// a byte order mark, semicolons and CRLF, as Excel opens it on a Turkish
// system. Every cell is quoted, and a text a spreadsheet would read as a
// formula, a date or a number is written so that it stays that text.
package csvfile

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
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

// Cell is one cell; the zero Cell is empty.
type Cell struct{ written string }

// Text is a cell a spreadsheet leaves as it is (asText).
func Text(text string) Cell { return Cell{asText(text)} }

// Number is a cell a spreadsheet may count with.
func Number(n int64) Cell { return Cell{strconv.FormatInt(n, 10)} }

// Time is t as a date a spreadsheet may sort by: zone's date and minute,
// 26.11.2026 14:05.
func Time(t time.Time, zone *time.Location) Cell {
	return Cell{t.In(zone).Format("02.01.2006 15:04")}
}

// String is what is written, unquoted.
func (c Cell) String() string { return c.written }

// Page returns the next rows of a file, none once there are no more.
type Page func() ([][]Cell, error)

// Open reads the first page, so that a failure is known before anything of the
// file is sent, and returns the file: header, then every page's rows. Reading
// it asks for the next page only once the last one is read, so it holds one
// page. A later page's failure is Read's error, never a file that ends early
// as if it were whole.
func Open(header []string, next Page) (io.Reader, error) {
	f := &file{next: next}
	f.buf.WriteString(bom)
	titles := make([]Cell, len(header))
	for i, title := range header {
		titles[i] = Text(title)
	}
	f.write(titles)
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

func (f *file) write(row []Cell) {
	for i, cell := range row {
		if i > 0 {
			f.buf.WriteByte(separator)
		}
		// Quoted whatever it holds: a program that splits at commas must not
		// find a new cell, and a formula in it, inside this one.
		f.buf.WriteByte('"')
		f.buf.WriteString(strings.ReplaceAll(cell.written, `"`, `""`))
		f.buf.WriteByte('"')
	}
	f.buf.WriteString(lineEnd)
}

const month = `(oca(k)?|şub(at)?|mar(t|ch)?|nis(an)?|may(is)?|haz(iran)?|tem(muz)?|ağu(stos)?|eyl(ül)?|eki(m)?|kas(im)?|ara(lik)?` +
	`|jan(uary)?|feb(ruary)?|apr(il)?|jun(e)?|jul(y)?|aug(ust)?|sep(tember)?|oct(ober)?|nov(ember)?|dec(ember)?)`

var (
	// numeric is digits with what dates, times, fractions and numbers are
	// written with: 5.1.10, 550 5.1.1, 3/4, 12-11, 10:30, 007, 1.234,5, %50.
	numeric = regexp.MustCompile(`^[(%₺$€]?\s*\d[\d\s.,:/()%₺$€-]*$`)
	// scientific is 1E5.
	scientific = regexp.MustCompile(`(?i)^\d+([.,]\d+)?e[+-]?\d+$`)
	// monthDate is a month's name beside a day or a year: 3 Mart, Kasım 2026.
	// It is asked of the text with every i alike (sameI): KASIM, NİSAN.
	sameI     = strings.NewReplacer("I", "i", "İ", "i", "ı", "i")
	monthDate = regexp.MustCompile(`(?i)^(\d{1,4}[\s./-]*` + month + `([\s./-]*\d{1,4})?|` + month + `[\s./-]*\d{1,4}([\s.,/-]+\d{1,4})?)$`)
)

// asText keeps a spreadsheet from reading text as something else. A leading
// apostrophe goes before one that starts with = + - @ (their full-width forms
// too), after any blanks, or with a tab or a line break, a formula (OWASP, CSV
// injection), and before one Excel would turn into a date or a number: on a
// Turkish system 5.1.10 becomes 05.01.2010.
func asText(text string) string {
	if text == "" {
		return text
	}
	start := strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	if strings.ContainsRune("\t\r\n", rune(text[0])) || strings.IndexAny(start, "=+-@＝＋－＠") == 0 ||
		numeric.MatchString(start) || scientific.MatchString(start) || monthDate.MatchString(sameI.Replace(start)) {
		return "'" + text
	}
	return text
}
