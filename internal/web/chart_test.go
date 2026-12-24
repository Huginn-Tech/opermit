package web

import (
	"encoding/xml"
	"html/template"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

// wellFormed fails when the markup of a chart does not close what it opens.
func wellFormed(t *testing.T, markup template.HTML) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader("<x>" + strings.ReplaceAll(string(markup), " data-tips", ` data-tips=""`) + "</x>"))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("%v in %s", err, markup)
		}
	}
}

func TestArcs(t *testing.T) {
	const around, gap = 314.0, 2.5
	for _, counts := range [][]int{{240, 107, 30}, {5}, {1, 0, 0}, {100_000, 1, 1, 1}, {1, 1, 1}} {
		sum, live := 0.0, 0
		for i, length := range arcs(counts, around, gap) {
			if (length > 0) != (counts[i] > 0) || length > 0 && length < 2 {
				t.Errorf("%v: arc %d is %v", counts, i, length)
			}
			sum += length
			if length > 0 {
				live++
			}
		}
		if live > 1 {
			sum += gap * float64(live)
		}
		if math.Abs(sum-around) > 1e-9 {
			t.Errorf("%v: %v of %v", counts, sum, around)
		}
	}
	for _, length := range arcs([]int{0, 0}, around, gap) {
		if length != 0 {
			t.Error("an arc for nothing")
		}
	}
}

func TestShares(t *testing.T) {
	for want, counts := range map[string][]int{
		"63.7% 28.4% 8.0%":  {240, 107, 30},
		"33.3% 33.3% 33.3%": {1, 1, 1},
		"100.0%":            {7},
		"– –":               {0, 0},
	} {
		if got := strings.Join(shares(counts), " "); got != want {
			t.Errorf("%v: %s, want %s", counts, got, want)
		}
	}
}

func TestGasScale(t *testing.T) {
	s := newGasScale(0, 5494, 5_872_280)
	if s.at(10_000_000) != "100" || len(s.ticks()) != 4 {
		t.Errorf("scale %v, ticks %v", s, s.ticks())
	}
	if wide := newGasScale(900, 20_000_000); wide.low != 2 || wide.high != 8 || wide.ticks()[0] != 1000 {
		t.Errorf("wide scale %v, ticks %v", wide, wide.ticks())
	}
	if lane := string(s.Lane(0, 0, 0)); strings.Contains(lane, "circle") || strings.Contains(lane, "NaN") {
		t.Errorf("not measured: %s", lane)
	}
	if lane := string(s.Lane(7000, 7000, 7000)); strings.Contains(lane, "range") {
		t.Errorf("one value has no range: %s", lane)
	}
	if head := string(s.Head()); !strings.Contains(head, `<text x="61.71%" y="12" data-tip="ERC-7562`) {
		t.Errorf("no limit in %s", head)
	}
	wellFormed(t, s.Head()+s.Lane(5494, 27_548, 44_676)+validationKey)
}

func TestBarAndDial(t *testing.T) {
	if drawBar(0, 10, "") != "" || drawBar(5, 0, "") != "" {
		t.Error("a bar for nothing")
	}
	if got := string(drawBar(20, 10, "v2")); !strings.Contains(got, `width="100%"`) {
		t.Errorf("over the top: %s", got)
	}
	for _, d := range []template.HTML{drawDial(1, 0, ""), drawDial(1, 100, "v1")} {
		if strings.Contains(string(d), "circle") {
			t.Errorf("no share to show: %s", d)
		}
	}
	wellFormed(t, drawBar(1, 3, "v2")+drawDial(5, 3, "red"))
}

func someOps(n int, at time.Time) []activityOp {
	out := make([]activityOp, n)
	for i := range out {
		out[i] = activityOp{Time: at, Gas: 50_000, Outcome: aa.Success, Link: "/tx/0x/0"}
	}
	return out
}

func TestActivitySlots(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 20, 0, 0, time.UTC)
	marks := []activityOp{
		{Link: "failed", Time: now.Add(-time.Minute), Gas: 2_000_000, Outcome: aa.Failed},
		{Link: "cheap", Time: now.Add(-time.Hour), Gas: 1000, Outcome: aa.Success},
		{Link: "dear", Time: now.Add(-2 * time.Hour), Gas: 2_000_000, Outcome: aa.Success},
		{Link: "unknown", Time: now, Outcome: aa.Success},
		{Link: "yesterday", Time: time.Date(2026, 2, 28, 23, 59, 59, 0, time.UTC), Outcome: aa.Reverted},
		{Link: "old", Time: now.AddDate(0, 0, -30), Outcome: aa.Success},
	}
	slots := activity{Now: now, Days: 2, Marks: marks}.slots()
	if len(slots) != 2 || slots[0].Reverted != 1 || slots[1].Ops != 4 || slots[1].Failed != 1 {
		t.Fatalf("slots %+v", slots)
	}
	var order []string
	for _, m := range slots[1].marks {
		order = append(order, m.Link)
	}
	if got := strings.Join(order, " "); got != "dear cheap unknown failed" {
		t.Errorf("order %s", got)
	}
	hours := activity{Now: now, Marks: []activityOp{
		{Time: now.Add(-24 * time.Hour)}, {Time: now.Add(-24*time.Hour + time.Second)}, {Time: now},
	}}.slots()
	if len(hours) != 25 || hours[0].Ops != 1 || hours[24].Ops != 1 {
		t.Errorf("hours %+v", hours)
	}
}

func TestActivityMark(t *testing.T) {
	o := store.Op{Hash: "0xbc6f00000000d7fa", TxHash: "0x90e0", Index: 1, Outcome: aa.Reverted, SignatureBytes: 2508, ValidationGas: 131323}
	o.Time = time.Date(2026, 12, 10, 16, 36, 25, 0, time.UTC)
	if m := activityMark(o); m.Tip != "bc6fd7fa 16:36:25 2508 131323 Reverted, No reason given" || m.Link != "/tx/0x90e0/1" {
		t.Errorf("%+v", m)
	}
}

func TestActivityDraw(t *testing.T) {
	now := time.Date(2026, 12, 22, 19, 41, 0, 0, time.UTC)
	home := activity{Now: now, Days: 14, Width: 768, Height: 198, List: "/operations?day="}

	home.Marks = someOps(80, now)
	home.Marks[0].Tip = `<script>"`
	c := home.Draw()
	wellFormed(t, c.HTML)
	svg := string(c.HTML)
	if c.Many || strings.Count(svg, "tabindex") != 80 || strings.Contains(svg, "<script") {
		t.Errorf("80 operations: %v", c.Note)
	}
	if !strings.Contains(svg, "/operations?day=2026-12-22") || !strings.Contains(svg, "19h 41m of 24h, UTC") {
		t.Error("today has no link or no hour")
	}

	home.Phone = 308
	for _, want := range []string{" few q8 y4", ">9<small> Dec</small>", `>16<small class="brief"> Dec</small>`, ">Today<", "80 operations in 7 days"} {
		if svg = string(home.Draw().HTML); !strings.Contains(svg, want) {
			t.Errorf("a phone: no %s in %s", want, svg)
		}
	}

	home.Marks = someOps(400, now)
	if c = home.Draw(); !c.Many || strings.Contains(string(c.HTML), "tabindex") {
		t.Error("400 operations on one day do not fit as dots")
	}

	home.Marks = someOps(maxDots+1, now)
	home.Counts = []store.Outcomes{{Time: now, Ops: 100_000, Failed: 20, Reverted: 1}}
	c = home.Draw()
	wellFormed(t, c.HTML)
	if svg = string(c.HTML); !c.Many || !strings.Contains(svg, ">100k<") && !strings.Contains(svg, ">100,000<") || len(svg) > 5000 {
		t.Errorf("100,000 operations: %d bytes, %s", len(svg), svg)
	}

	for _, days := range []int{0, 14} {
		c = activity{Now: now, Days: days, Width: 354, Height: 140}.Draw()
		wellFormed(t, c.HTML)
		if strings.Contains(string(c.HTML), "NaN") || !strings.Contains(string(c.HTML), "0 operations in") {
			t.Errorf("empty: %s", c.HTML)
		}
	}
}

func TestRing(t *testing.T) {
	got := drawRing(112, 12, "operations", []ringPart{{"Account", 240, "s1", "/operations?payer=account"}, {`<b>`, 107, "s2", ""}, {"Not charged", 30, "hol", ""}, {"Unknown", 0, "unk", ""}})
	wellFormed(t, got)
	if s := string(got); !strings.Contains(s, ">377<") || strings.Contains(s, "<b>\n") || strings.Count(s, "<circle") != 4 {
		t.Errorf("ring %s", s)
	}
	wellFormed(t, drawRing(112, 12, "operations", nil))
}
