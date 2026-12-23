package csvfile

import (
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func pages(all ...[][]string) (Page, *int) {
	asked := 0
	return func() ([][]Cell, error) {
		asked++
		if asked > len(all) {
			return nil, nil
		}
		return texts(all[asked-1]...), nil
	}, &asked
}

func texts(rows ...[]string) [][]Cell {
	page := make([][]Cell, len(rows))
	for i, row := range rows {
		for _, text := range row {
			page[i] = append(page[i], Text(text))
		}
	}
	return page
}

func TestFileIsWhatExcelOpens(t *testing.T) {
	next, _ := pages([][]string{{"Ayşe Yılmaz", `"Sky"; Lab`}}, [][]string{{"Ali\nCan", ""}})
	f, err := Open([]string{"Ad", "Not"}, next)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	want := "\xef\xbb\xbf" + `"Ad";"Not"` + "\r\n" + `"Ayşe Yılmaz";"""Sky""; Lab"` + "\r\n" + "\"Ali\nCan\";\"\"\r\n"
	if string(raw) != want {
		t.Errorf("file\n%q\nwant\n%q", raw, want)
	}
}

func TestACellIsNeverAFormula(t *testing.T) {
	for cell, want := range map[string]string{
		`=HYPERLINK("https://x")`: `'=HYPERLINK("https://x")`,
		"+90 555":                 "'+90 555",
		"-1+1":                    "'-1+1",
		"@SUM(A1)":                "'@SUM(A1)",
		"\t=1":                    "'\t=1",
		"\r=1":                    "'\r=1",
		"\nx":                     "'\nx",
		"  =1+1":                  "'  =1+1",
		"\u00a0=1+1":              "'\u00a0=1+1",
		"＝1+1":                    "'＝1+1",
		"a=1":                     "a=1",
		"ayse+x@ornek.example":    "ayse+x@ornek.example",
		"":                        "",
	} {
		if got := asText(cell); got != want {
			t.Errorf("asText(%q) = %q, want %q", cell, got, want)
		}
	}

	// A comma does not open a new cell for a program that splits at commas.
	next, _ := pages([][]string{{"Ayşe,=1+1", "x"}})
	f, err := Open([]string{"Ad", "Not"}, next)
	if err != nil {
		t.Fatal(err)
	}
	r := csv.NewReader(f)
	r.LazyQuotes, r.FieldsPerRecord = true, -1
	records, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if len(record) != 1 {
			t.Errorf("split at commas: %q", record)
		}
	}
}

// Excel turns 5.1.10 into 05.01.2010 on a Turkish system: a text that reads as
// a date or a number stays that text, and a count and a date stay what they
// are.
func TestATextIsNeverADateOrANumber(t *testing.T) {
	for _, text := range []string{
		"5.1.10", "5.1.1", "4.7", "5.7.133", "550 5.1.1", "3/4", "12-11", "10:30", "26.11.2026 14:05", "12", "007",
		"1.234,5", "%50", "50%", "₺100", "(12)", "1E5", "1,5e-3", " 5.1.10 ", "3 Mart", "3 mart 2026", "Kasım 2026",
		"Mar-5", "15 Oca", "Ağu 7", "EKİ 12", "KASIM 2026", "3 APRIL", "AĞUSTOS 5", "May 5, 2026",
	} {
		if got := Text(text).String(); got != "'"+text {
			t.Errorf("Text(%q) = %q, want it as text", text, got)
		}
	}
	for _, text := range []string{
		"RCPT TO 550 5.1.1", "5.4.1 AS(201806281)", "Kasım bülteni", "Mart", "3. sınıflar", "2026 Güz", "Mayıs Ak",
		"uye1@ornek.example.net", "1@ornek.example.net", "ARTLAB 2026", "7e", "e5",
	} {
		if got := Text(text).String(); got != text {
			t.Errorf("Text(%q) = %q, want it as it is", text, got)
		}
	}
	if got := Number(1234).String(); got != "1234" {
		t.Errorf("Number(1234) = %q", got)
	}
	if got := Time(time.Date(2026, 11, 26, 11, 5, 0, 0, time.UTC), time.FixedZone("", 3*60*60)).String(); got != "26.11.2026 14:05" {
		t.Errorf("Time = %q", got)
	}
}

// One page is held at a time: the next is asked for once the last is read.
func TestPagesAreReadAsTheFileIs(t *testing.T) {
	big := strings.Repeat("x", 1000)
	next, asked := pages([][]string{{big}}, [][]string{{big}}, [][]string{{big}})
	f, err := Open([]string{"Ad"}, next)
	if err != nil {
		t.Fatal(err)
	}
	if *asked != 1 {
		t.Fatalf("%d pages read before the file is, want 1", *asked)
	}
	if _, err := io.ReadFull(f, make([]byte, 900)); err != nil || *asked != 1 {
		t.Fatalf("%d pages read (%v) with the first still unread, want 1", *asked, err)
	}
	if _, err := io.Copy(io.Discard, f); err != nil {
		t.Fatal(err)
	}
}

func TestAFailureIsNotAShorterFile(t *testing.T) {
	boom := errors.New("boom")
	if _, err := Open([]string{"Ad"}, func() ([][]Cell, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Errorf("the first page's failure: %v", err)
	}

	calls := 0
	f, err := Open([]string{"Ad"}, func() ([][]Cell, error) {
		if calls++; calls > 1 {
			return nil, boom
		}
		return texts([]string{"Ayşe"}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(f); !errors.Is(err, boom) {
		t.Errorf("a later page's failure reads as %v", err)
	}
	if _, err := f.Read(make([]byte, 1)); !errors.Is(err, boom) || calls != 2 {
		t.Errorf("read again: %v, %d pages asked for", err, calls)
	}
}
