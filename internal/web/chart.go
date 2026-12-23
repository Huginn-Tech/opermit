package web

import (
	"fmt"
	"html/template"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

// The charts are SVG written here, so a page shows them before any script
// runs. Positions across are percentages and everything else is in pixels: a
// chart fills its place at every width, its dots stay round and its lines
// thin. A size that comes from a number is an attribute, never a style. Texts
// and links from the caller are escaped here.

var escaped = template.HTMLEscapeString

// px writes a coordinate or a percentage with two decimals at most.
func px(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// told is a tooltip that a screen reader gets as well.
func told(text string) string {
	text = escaped(text)
	return ` data-tip="` + text + `" aria-label="` + strings.ReplaceAll(text, "\n", ", ") + `"`
}

// gasTone is the colour class of an amount of validation gas, v0 when it was
// not measured.
func gasTone(gas int64) string {
	switch {
	case gas <= 0:
		return "v0"
	case gas < 100_000:
		return "v1"
	case gas < 1_000_000:
		return "v2"
	}
	return "v3"
}

// drawBar is a value as a part of top. The class sets its colour.
func drawBar(value, top int64, class string) template.HTML {
	if value <= 0 || top <= 0 {
		return ""
	}
	width := min(100, max(0.4, float64(value)/float64(top)*100))
	return template.HTML(fmt.Sprintf(`<svg class="bar %s" width="%s%%" aria-hidden="true"></svg>`, escaped(class), px(width)))
}

// drawDial is a small ring that shows how much of a limit was used. Under 2 % it
// would show nothing, so only its place is kept.
func drawDial(used, limit int64, class string) template.HTML {
	const radius, around = 7, 2 * math.Pi * 7
	var share float64
	if limit > 0 {
		share = min(1, float64(used)/float64(limit))
	}
	if share < 0.02 {
		return `<svg class="dial" width="18" height="18" aria-hidden="true"></svg>`
	}
	return template.HTML(fmt.Sprintf(`<svg class="dial %s" width="18" height="18" aria-hidden="true"><circle cx="9" cy="9" r="%d"/>`+
		`<circle class="used" cx="9" cy="9" r="%[2]d" transform="rotate(-90 9 9)" stroke-dasharray="%s 99"/></svg>`,
		escaped(class), radius, px(share*around)))
}

// ringPart is one part of a ring. Its class is s1, s2, hol for an outline or unk
// for a quiet grey.
type ringPart struct {
	Name        string
	N           int
	Class, Link string
}

// drawRing draws the parts of a total as arcs, with a legend beside them.
func drawRing(size, width int, label string, parts []ringPart) template.HTML {
	counts, names := make([]int, len(parts)), make([]string, len(parts))
	total := 0
	for i, p := range parts {
		counts[i], names[i] = p.N, p.Name+" "+num(p.N)
		total += p.N
	}
	const gap = 2.5
	middle, radius := float64(size)/2, float64(size-width)/2
	lengths, percent := arcs(counts, 2*math.Pi*radius, gap), shares(counts)

	var b strings.Builder
	fmt.Fprintf(&b, `<div class="ring"><svg width="%d" height="%[1]d" role="img" aria-label="%s" data-tips><g aria-hidden="true" transform="rotate(-90 %s %[3]s)">`,
		size, escaped(strings.Join(names, ", ")), px(middle))
	circle := func(class string, width, length, at float64, tip string) {
		fmt.Fprintf(&b, `<circle class="%s" cx="%s" cy="%[2]s" r="%s" stroke-width="%s" stroke-dasharray="%s 9999" stroke-dashoffset="%s"%s/>`,
			escaped(class), px(middle), px(radius), px(width), px(length), px(-at), tip)
	}
	if total == 0 {
		circle("unk", float64(width), 9999, 0, "")
	}
	at := 0.0
	for i, p := range parts {
		if p.N == 0 {
			continue
		}
		open, end := fmt.Sprintf(`<g class="k%d">`, i), "</g>"
		if p.Link != "" {
			open, end = fmt.Sprintf(`<a class="k%d" href="%s" tabindex="-1">`, i, escaped(p.Link)), "</a>"
		}
		b.WriteString(open)
		tip := fmt.Sprintf("%s\n%s of %s, %s", p.Name, num(p.N), num(total), percent[i])
		circle(p.Class, float64(width), lengths[i], at, ` data-tip="`+escaped(tip)+`"`)
		if p.Class == "hol" { // the outline is what the ground leaves of the arc
			circle("hole", float64(width)-2.6, max(0, lengths[i]-2.6), at+1.3, "")
		}
		b.WriteString(end)
		at += lengths[i] + gap
	}
	fmt.Fprintf(&b, `</g><text x="50%%" y="%s" class="total">%s</text><text x="50%%" y="%s">%s</text></svg><ul>`,
		px(middle+3), num(total), px(middle+20), escaped(label))
	for i, p := range parts {
		name := "<span>" + escaped(p.Name) + "</span>"
		if p.Link != "" {
			name = `<a href="` + escaped(p.Link) + `">` + name + "</a>"
		}
		fmt.Fprintf(&b, `<li class="k%d"><i class="%s"></i>%s<b>%s</b><em>%s</em></li>`, i, escaped(p.Class), name, num(p.N), percent[i])
	}
	b.WriteString("</ul></div>")
	return template.HTML(b.String())
}

// arcs divides the way around a ring among the counts, with a gap after each
// of several arcs. An arc is 2 px at least; the longest one gives the
// difference.
func arcs(counts []int, around, gap float64) []float64 {
	total, live, longest := 0, 0, 0
	for i, n := range counts {
		total += n
		if n > 0 {
			live++
		}
		if n > counts[longest] {
			longest = i
		}
	}
	if live == 1 {
		gap = 0
	}
	out := make([]float64, len(counts))
	rest := around
	for i, n := range counts {
		if n > 0 {
			out[i] = max(2, float64(n)/float64(total)*around-gap)
			rest -= out[i] + gap
		}
	}
	if live > 0 {
		out[longest] += rest
	}
	return out
}

// shares are the percentages of counts in their sum.
func shares(counts []int) []string {
	total := 0
	for _, n := range counts {
		total += n
	}
	out := make([]string, len(counts))
	for i, n := range counts {
		out[i] = pct(float64(n), float64(total))
	}
	return out
}

// trendDay is what a trend shows for one UTC day.
type trendDay struct {
	Day   time.Time
	Value float64
}

// drawTrend is a row of n small columns, one per day, today last. All rows that
// are compared share top. say writes a value for the tooltip.
func drawTrend(now time.Time, days []trendDay, n int, top float64, say func(float64) string) template.HTML {
	first := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-n)
	values := make([]float64, n)
	for _, d := range days {
		if i := slotOf(d.Day, first, 24*time.Hour); i >= 0 && i < n {
			values[i] += d.Value
		}
	}
	tips := make([]string, n)
	most := 0
	for i, v := range values {
		if v > values[most] {
			most = i
		}
		tips[i] = day(first.AddDate(0, 0, i)) + "\n" + say(v)
	}
	label := fmt.Sprintf("Last %d days", n)
	if values[most] > 0 {
		label += ", most on " + day(first.AddDate(0, 0, most)) + ", " + say(values[most])
	}
	return drawColumns(values, tips, top, label)
}

func drawColumns(values []float64, tips []string, top float64, label string) template.HTML {
	const height = 27
	var b strings.Builder
	for i, v := range values {
		size := `class="none"`
		if v > 0 && top > 0 {
			size = `height="` + px(min(height, max(2, math.Round(v/top*height)))) + `"`
		}
		fmt.Fprintf(&b, `<svg %s data-tip="%s"></svg>`, size, escaped(tips[i]))
	}
	return template.HTML(`<span class="cols" role="img" data-tips aria-label="` + escaped(label) + `">` + b.String() + "</span>")
}

// slotOf is the number of the day or hour that holds t, counted from first.
func slotOf(t, first time.Time, step time.Duration) int {
	return int(math.Floor(float64(t.Sub(first)) / float64(step)))
}

// gasScale is a logarithmic scale for validation gas.
type gasScale struct{ low, high float64 } // powers of ten

// newGasScale reaches from 4,000 to 10 million gas, and further when a value
// needs it.
func newGasScale(values ...int64) gasScale {
	s := gasScale{math.Log10(4000), 7}
	for _, v := range values {
		if v > 0 {
			p := math.Log10(float64(v))
			if p < s.low {
				s.low = math.Floor(p)
			}
			s.high = max(s.high, math.Ceil(p))
		}
	}
	return s
}

// at is the place of a value in percent of the width.
func (s gasScale) at(gas int64) string {
	return px((math.Log10(float64(gas)) - s.low) / (s.high - s.low) * 100)
}

// ticks are the powers of ten inside the scale.
func (s gasScale) ticks() []int64 {
	var out []int64
	for p := math.Floor(s.low) + 1; p <= s.high; p++ {
		out = append(out, int64(math.Round(math.Pow(10, p))))
	}
	return out
}

// Head names the lines of the scale, for the head of the column.
func (s gasScale) Head() template.HTML {
	var b strings.Builder
	b.WriteString(`<svg class="lane head">`)
	for _, v := range s.ticks() {
		name := num(v)
		for _, u := range []struct {
			size int64
			name string
		}{{1e9, "B"}, {1e6, "M"}, {1e3, "k"}} {
			if v >= u.size {
				name = num(v/u.size) + u.name
				break
			}
		}
		fmt.Fprintf(&b, `<text x="%s%%" y="12">%s</text>`, s.at(v), name)
	}
	b.WriteString("</svg>")
	return template.HTML(b.String())
}

// Lane is one row on the scale: a line from the lowest to the highest value
// and a dot at the median, or only the lines of the scale when nothing was
// measured.
func (s gasScale) Lane(low, median, high int64) template.HTML {
	var b strings.Builder
	says := "Not measured"
	if median > 0 {
		says = num(median) + " validation gas"
		if low > 0 && low < high {
			says = fmt.Sprintf("Median %s\n%s to %s", num(median), num(low), num(high))
		}
	}
	fmt.Fprintf(&b, `<svg class="lane %s" role="img" data-tips aria-label="%s">`, gasTone(median), strings.ReplaceAll(says, "\n", ", "))
	for _, v := range s.ticks() {
		fmt.Fprintf(&b, `<rect class="tick" x="%s%%" y="-1" width="1" height="100%%"/>`, s.at(v))
	}
	if median > 0 {
		fmt.Fprintf(&b, `<line class="lead" x2="%s%%" y1="50%%" y2="50%%"/>`, s.at(median))
		if low > 0 && low < high {
			fmt.Fprintf(&b, `<line class="range" x1="%s%%" x2="%s%%" y1="50%%" y2="50%%"/>`, s.at(low), s.at(high))
		}
		fmt.Fprintf(&b, `<circle cx="%s%%" cy="50%%" r="5" data-tip="%s"/>`, s.at(median), says)
	}
	b.WriteString("</svg>")
	return template.HTML(b.String())
}

// maxDots is the most operations a chart shows one by one.
const maxDots = 1000

// activityOp is one operation in the activity chart.
type activityOp struct {
	ID        string // short, its own
	Time      time.Time
	Gas       int64 // validation gas, 0 when not measured
	Outcome   string
	Link, Tip string
}

func (m activityOp) failed() bool { return m.Outcome == aa.Failed || m.Outcome == aa.Reverted }

// level puts the operations of a day in order: the most gas at the bottom,
// failures on top.
func (m activityOp) level() int {
	level := int('3' - gasTone(m.Gas)[1])
	if m.failed() {
		level += 4
	}
	return level
}

// activity is the operations of some days, or of the last 24 hours when Days
// is 0. Marks has all of them. When these are more than maxDots, Counts is
// read in their place.
type activity struct {
	Now           time.Time
	Days          int
	Width, Height int  // the least width the chart is laid out for
	Card          bool // in a third of the page
	Marks         []activityOp
	Counts        []store.Outcomes
	List          string // the list of a day: the date is put behind it
}

// activityChart is the drawing and the words around it.
type activityChart struct {
	Many      bool // columns, not dots
	Note, Tip string
	Key, SVG  template.HTML
}

// slot is one day or hour of the chart.
type slot struct {
	store.Outcomes
	marks []activityOp
}

func (a activity) step() time.Duration {
	if a.Days == 0 {
		return time.Hour
	}
	return 24 * time.Hour
}

// slots sorts the operations into the days or hours of the chart, the oldest
// first. 24 hours reach into 25 of them.
func (a activity) slots() []slot {
	n, step := a.Days, a.step()
	if n == 0 {
		n = 25
	}
	first := a.Now.UTC().Truncate(step).Add(-step * time.Duration(n-1))
	out := make([]slot, n)
	for i := range out {
		out[i].Time = first.Add(step * time.Duration(i))
	}
	if len(a.Marks) > maxDots {
		for _, c := range a.Counts {
			if i := slotOf(c.Time, first, step); i >= 0 && i < n {
				out[i].Ops += c.Ops
				out[i].Failed += c.Failed
				out[i].Reverted += c.Reverted
			}
		}
		return out
	}
	for _, m := range a.Marks {
		i := slotOf(m.Time, first, step)
		if i < 0 || i >= n || a.Days == 0 && a.Now.Sub(m.Time) >= 24*time.Hour {
			continue
		}
		s := &out[i]
		s.Ops++
		switch m.Outcome {
		case aa.Failed:
			s.Failed++
		case aa.Reverted:
			s.Reverted++
		}
		s.marks = append(s.marks, m)
	}
	for _, s := range out {
		slices.SortStableFunc(s.marks, func(x, y activityOp) int {
			if d := x.level() - y.level(); d != 0 {
				return d
			}
			return x.Time.Compare(y.Time)
		})
	}
	return out
}

// layout is the measures that all days of a chart share, in pixels.
type layout struct {
	column float64 // width of a day when the chart is at its narrowest
	pitch  float64 // from dot to dot, 0 when the days are columns
	across int     // dots side by side
	top    float64 // kept free for the numbers
	above  bool    // the failures stand above the total, not beside it
	short  bool    // 1.2k in place of 1,234
}

func (l layout) tight() bool { return l.column < 44 }

// width of what stands on a day: the dots side by side, or the column.
func (l layout) width() float64 {
	if l.pitch == 0 {
		return min(30, l.column-14)
	}
	return float64(l.across) * l.pitch
}

// write is a number over a day.
func (l layout) write(n int) string {
	switch {
	case !l.short || n < 1000:
		return num(n)
	case n < 9950:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
	}
	return num((n+500)/1000) + "k"
}

// textWidth of a number in the 12 px type of the chart, whose digits are
// equally wide.
func textWidth(s string) float64 {
	const digit = 7.3
	w := 0.0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			w += digit
		} else {
			w += digit / 2
		}
	}
	return w
}

// layout finds the largest dots with which the busiest day fits, in the
// narrowest stack that does.
func (a activity) layout(slots []slot) layout {
	l := layout{column: float64(a.Width) / float64(len(slots)), top: 16}
	most, total, dots := 0, 0, 0
	for _, s := range slots {
		most, total, dots = max(most, s.Ops), total+s.Ops, dots+len(s.marks)
		l.short = l.short || textWidth(num(s.Ops)) >= l.column-3
	}
	for _, s := range slots {
		if s.Bad() > 0 && textWidth(l.write(s.Ops))+textWidth(l.write(s.Bad()))+19 > l.column {
			l.above, l.top = true, 30
		}
	}
	if dots < total {
		return l
	}
	pitches, margin, least := []float64{10.5, 9, 7.5, 6}, 10.0, 2
	if a.Days == 0 {
		least = 1
	} else if l.tight() {
		pitches, margin = append(pitches, 5), 4
	}
	for _, pitch := range pitches {
		widest := max(1, int((l.column-margin)/pitch))
		for n := min(least, widest); n <= widest; n++ {
			if math.Ceil(float64(most)/float64(n))*pitch <= float64(a.Height)-l.top {
				l.pitch, l.across = pitch, n
				return l
			}
		}
	}
	return l
}

// Draw is one dot per operation, stacked by day, or one column per day when
// there are too many for that. No dot ever stands for several operations.
func (a activity) Draw() activityChart {
	slots := a.slots()
	l := a.layout(slots)
	most, total, bad := 1, 0, 0
	for _, s := range slots {
		most, total, bad = max(most, s.Ops), total+s.Ops, bad+s.Bad()
	}
	period := plural(a.Days, "day")
	if a.Days == 0 {
		period = "24 hours"
	}
	class := "dots wide"
	if a.Card {
		class = "dots"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<div class="%s" data-tips><svg height="%d" role="group" aria-label="%s in %s, %s failed or reverted">`,
		class, a.Height+22, plural(total, "operation"), period, num(bad))
	for i, s := range slots {
		at := (float64(i) + 0.5) / float64(len(slots)) * 100
		fmt.Fprintf(&b, `<svg x="%s%%">`, px(at)) // from here on 0 is the middle of the day
		a.day(&b, l, s, len(slots), i, most)
		if l.pitch > 0 {
			drawDots(&b, l, s.marks, float64(a.Height))
		}
		b.WriteString("</svg>")
	}
	fmt.Fprintf(&b, `<line x2="100%%" y1="%s" y2="%[1]s"/></svg></div>`, px(float64(a.Height)+1.5))

	c := activityChart{Many: l.pitch == 0, SVG: template.HTML(b.String()), Key: activityKey(l.pitch == 0, a.Card, slots)}
	c.Note, c.Tip = "One dot per operation", "The highest validation gas at the bottom, failures on top."
	switch {
	case c.Many && a.Days == 0:
		c.Note, c.Tip = "Operations by hour", ""
	case c.Many:
		c.Note, c.Tip = "Operations by day", ""
	case a.Card: // its key has no title
		c.Note, c.Tip = "By validation gas", "One dot per operation. "+c.Tip
	}
	if a.Days == 0 {
		c.Note += ", UTC"
	}
	c.Tip = strings.TrimPrefix(c.Tip+"\nAn operation sent in two bundles counts twice", "\n")
	return c
}

// day writes what belongs to a day as a whole: its numbers, its date, its
// column, and the ground that opens its list.
func (a activity) day(b *strings.Builder, l layout, s slot, n, i, most int) {
	last, height, share := i == n-1, float64(a.Height), 100/float64(n)
	width := l.width()
	name := a.dateText(l, s.Time, i, last)
	if s.Ops == 0 && !(last && a.Days > 0) {
		b.WriteString(name)
		return
	}
	open, end := a.dayTag(l, s, last)
	fmt.Fprintf(b, `%s<rect class="hit" x="%s%%" y="-6" width="%s%%" height="%s" rx="4"/>`, open, px(-share*0.485), px(share*0.97), px(height+30))
	if s.Ops > 0 {
		stack := math.Ceil(float64(s.Ops)/float64(max(1, l.across))) * l.pitch
		if l.pitch == 0 {
			stack = max(2, float64(s.Ops)/float64(most)*(height-l.top-2))
			drawColumn(b, s.Outcomes, stack, width, height)
		}
		a.numbers(b, l, s.Outcomes, height-stack-6)
	}
	b.WriteString(name + end)
}

// dayTag is the element around a day: a link to its list where there is one.
// It has a tooltip only where that says more than what is seen.
func (a activity) dayTag(l layout, s slot, last bool) (open, end string) {
	name := day(s.Time)
	if a.Days == 0 {
		name += ", " + s.Time.Format("15:04")
	}
	if last && a.Days > 0 {
		gone := a.Now.Sub(s.Time)
		name += fmt.Sprintf(", %dh %02dm of 24h, UTC", int(gone.Hours()), int(gone.Minutes())%60)
	}
	says := name + "\n" + plural(s.Ops, "operation")
	var split []string
	if s.Failed > 0 {
		split = append(split, num(s.Failed)+" failed")
	}
	if s.Reverted > 0 {
		split = append(split, num(s.Reverted)+" reverted")
	}
	if len(split) > 0 {
		says += "\n" + strings.Join(split, ", ")
	}
	if a.Days == 0 || a.List == "" || s.Ops == 0 {
		return `<g class="h" role="img" tabindex="0"` + told(says) + ">", "</g>"
	}
	label := told(says)
	if !last && !l.tight() && s.Bad() == 0 {
		label = ` aria-label="` + strings.ReplaceAll(says, "\n", ", ") + `"`
	}
	return `<a class="n" href="` + escaped(a.List+s.Time.Format("2006-01-02")) + `"` + label + ">", "</a>"
}

// dateText names a day under the line. Of the hours every third has a name.
func (a activity) dateText(l layout, t time.Time, i int, last bool) string {
	x, middle, text := 1-l.width()/2, "", strconv.Itoa(t.Day())
	switch {
	case a.Days == 0:
		x, middle, text = 0, " m", t.Format("15:04")
		if t.Hour() == 0 {
			text = day(t)
		}
		if t.Hour()%3 != 0 || last {
			return ""
		}
	case l.tight():
	case last:
		text = "Today"
	case i == 0 || t.Day() == 1:
		text += t.Format("<tspan> Jan</tspan>")
	}
	return fmt.Sprintf(`<text class="d%s" aria-hidden="true" x="%s" y="%d">%s</text>`, middle, px(x), a.Height+18, text)
}

// numbers writes the total over a day and, behind a small red ring, how many
// of them failed or were reverted.
func (a activity) numbers(b *strings.Builder, l layout, c store.Outcomes, y float64) {
	total, bad := l.write(c.Ops), l.write(c.Bad())
	wide, red := textWidth(total), 0.0
	if c.Bad() > 0 {
		red = 9 + textWidth(bad)
	}
	long := wide
	if l.above {
		long = max(wide, red)
	} else if red > 0 {
		long += 5 + red
	}
	left := max(1-l.column/2, min(1-l.width()/2, l.column/2-2-long))
	x, xRed, yRed := left, left+wide+5, y
	if a.Days == 0 { // one narrow stack: all text is centred on it
		x = -long / 2
		xRed = x + wide + 5
	}
	if l.above {
		yRed, xRed = y-14, x
		if a.Days == 0 {
			x, xRed = -wide/2, -red/2
		}
	}
	fmt.Fprintf(b, `<text x="%s" y="%s">%s</text>`, px(x), px(y), total)
	if red > 0 {
		fmt.Fprintf(b, `<circle class="o" cx="%s" cy="%s" r="2.7"/><text class="no" x="%s" y="%s">%s</text>`,
			px(xRed+3), px(yRed-4.2), px(xRed+9), px(yRed), bad)
	}
}

// drawColumn is a day without dots. The failed part stands on top at its true
// height, or not at all under 2 px: the number over the column still says it.
func drawColumn(b *strings.Builder, c store.Outcomes, stack, width, height float64) {
	bad, rest := stack*float64(c.Bad())/float64(c.Ops), stack
	if bad < 2 {
		bad = 0
	} else {
		rest -= bad + 1.5
	}
	if rest > 0 && c.Bad() < c.Ops {
		fmt.Fprintf(b, `<rect class="b" x="%s" y="%s" width="%s" height="%s" rx="1.5"/>`, px(-width/2), px(height-rest), px(width), px(rest))
	}
	if bad > 0 {
		fmt.Fprintf(b, `<rect class="b no" x="%s" y="%s" width="%s" height="%s" rx="1"/>`,
			px(0.75-width/2), px(height-stack+0.75), px(width-1.5), px(max(0.5, bad-1.5)))
	}
}

// drawDots writes the operations of a day. They are for the pointer: with the
// keyboard, and for a screen reader, the day opens the list of them.
func drawDots(b *strings.Builder, l layout, marks []activityOp, height float64) {
	if len(marks) == 0 {
		return
	}
	b.WriteString(`<g aria-hidden="true">`)
	for i, m := range marks {
		x := (float64(i%l.across) + 0.5 - float64(l.across)/2) * l.pitch
		y := height - (float64(i/l.across)+0.5)*l.pitch
		class, r := gasTone(m.Gas), l.pitch*0.39
		if m.failed() {
			class, r = "bad "+class, r-0.6
		}
		fmt.Fprintf(b, `<a href="%s" class="%s" data-id="%s" tabindex="-1" data-tip="%s"><circle cx="%s" cy="%s" r="%s"/>`,
			escaped(m.Link), class, escaped(m.ID), escaped(m.Tip), px(x), px(y), px(r))
		if m.failed() && m.Gas > 0 && l.pitch >= 7.5 {
			fmt.Fprintf(b, `<circle class="c" cx="%s" cy="%s" r="%s"/>`, px(x), px(y), px(l.pitch*0.18))
		}
		b.WriteString("</a>")
	}
	b.WriteString("</g>")
}

// activityKey says what the marks of the activity chart are. In a card of a
// third of the page it names only the tones that occur, in short words.
func activityKey(many, small bool, slots []slot) template.HTML {
	if many {
		return `<ul class="key"><li><i class="sq"></i>Operations</li><li><i class="sq no"></i>Failed or reverted</li></ul>`
	}
	seen := map[string]bool{}
	for _, s := range slots {
		seen["bad"] = seen["bad"] || s.Bad() > 0
		for _, m := range s.marks {
			seen[gasTone(m.Gas)] = true
		}
	}
	out := `<ul class="key">`
	if !small {
		out += `<li class="t">Validation gas</li>`
	}
	for _, k := range []struct{ tone, item string }{
		{"v1", `<li><i class="od v1"></i><span>Under </span><span>&lt;</span>100k</li>`},
		{"v2", `<li><i class="od v2"></i>100k to 1M</li>`},
		{"v3", `<li><i class="od v3"></i><span>Over </span><span>&gt;</span>1M</li>`},
		{"bad", `<li class="fl"><i class="od bad v1"></i>Failed or reverted</li>`},
	} {
		if !small || seen[k.tone] {
			out += k.item
		}
	}
	return template.HTML(out + "</ul>")
}

// validationKey says what the marks of a lane are.
const validationKey template.HTML = `<ul class="key"><li><i class="range"></i>Lowest to highest</li><li><i class="median"></i>Median</li></ul>`
