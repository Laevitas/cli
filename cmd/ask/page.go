package ask

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// page prints the assistant's Markdown as it arrives, cleaned and laid out for a
// terminal of the given width. Width 0 (a pipe, or --wide) keeps the Markdown as it is.
type page struct {
	out        io.Writer
	width      int
	backendURL string

	pending string   // the line under way: cleaned only when whole, so nothing hides in a cut
	table   []string // the rows of a table under way
	code    bool
}

var (
	markdownLink = regexp.MustCompile(`!?\[([^\]\n]+)\]\(([^)\s]*)\)`)
	emphasis     = regexp.MustCompile("\\*\\*([^*\\n]+)\\*\\*|`([^`\\n]+)`")
	listItem     = regexp.MustCompile(`^\s*(?:[-*•]|\d+[.)])\s+`)
	tableRule    = regexp.MustCompile(`^\s*\|?[\s:|-]+\|?\s*$`)
)

func (p *page) write(text string) {
	p.pending += text
	for {
		line, rest, whole := strings.Cut(p.pending, "\n")
		if !whole {
			return
		}
		p.pending = rest
		p.line(SanitizeAnswerText(line))
	}
}

// end prints what is left when the answer is complete.
func (p *page) end() {
	if p.pending != "" {
		p.write("\n")
	}
	p.flushTable()
	p.code = false
}

func (p *page) raw(text string) { fmt.Fprint(p.out, text) }

func (p *page) line(line string) {
	if p.width <= 0 {
		p.raw(line + "\n")
		return
	}
	trimmed := strings.TrimSpace(line)
	if !p.code && strings.HasPrefix(trimmed, "|") {
		p.table = append(p.table, trimmed)
		return
	}
	p.flushTable()
	if strings.HasPrefix(trimmed, "```") {
		p.code = !p.code
		return
	}
	if p.code {
		p.raw("  " + line + "\n")
		return
	}
	line = p.plain(line)
	if strings.HasPrefix(line, "#") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
	}
	hang := strings.Repeat(" ", lipgloss.Width(listItem.FindString(line)))
	p.raw(wrap(line, p.width, hang) + "\n")
}

// plain drops Markdown signs. A link to the app is written out, any other link stays as its words.
func (p *page) plain(line string) string {
	line = markdownLink.ReplaceAllStringFunc(line, func(match string) string {
		parts := markdownLink.FindStringSubmatch(match)
		if link := appLink(p.backendURL, parts[2]); link != "" && !strings.HasPrefix(match, "!") {
			return parts[1] + " (" + link + ")"
		}
		return parts[1]
	})
	return emphasis.ReplaceAllString(line, "$1$2")
}

func wrap(line string, width int, hang string) string {
	room := width - len(hang)
	if lipgloss.Width(line) <= width || room < 20 {
		return line
	}
	first, rest, _ := strings.Cut(ansi.Wordwrap(line, width, ""), "\n")
	if rest == "" {
		return first
	}
	rest = strings.ReplaceAll(rest, "\n", " ")
	return first + "\n" + hang + strings.ReplaceAll(ansi.Wordwrap(rest, room, ""), "\n", "\n"+hang)
}

func (p *page) flushTable() {
	if len(p.table) == 0 {
		return
	}
	var rows [][]string
	for n, line := range p.table {
		if n == 1 && tableRule.MatchString(line) {
			continue
		}
		cells := strings.Split(strings.Trim(strings.ReplaceAll(line, `\|`, "\x00"), "|"), "|")
		for i, cell := range cells {
			cells[i] = strings.ReplaceAll(strings.TrimSpace(p.plain(cell)), "\x00", "|")
		}
		rows = append(rows, cells)
	}
	p.table = nil
	p.raw(layTable(rows, p.width))
}

// layTable lines up the columns. A table wider than the terminal becomes one block for
// each row, so that no figure is cut off or torn from its heading.
func layTable(rows [][]string, width int) string {
	if len(rows) == 0 {
		return ""
	}
	columns := make([]int, 0)
	for _, row := range rows {
		for i, cell := range row {
			if i == len(columns) {
				columns = append(columns, 0)
			}
			columns[i] = max(columns[i], lipgloss.Width(cell))
		}
	}
	total := 2 * (len(columns) - 1)
	for _, w := range columns {
		total += w
	}
	var out strings.Builder
	if total <= width || len(rows) == 1 {
		for n, row := range rows {
			var line strings.Builder
			for i, cell := range row {
				line.WriteString(cell + strings.Repeat(" ", columns[i]-lipgloss.Width(cell)+2))
			}
			out.WriteString(strings.TrimRight(line.String(), " ") + "\n")
			if n == 0 && len(rows) > 1 {
				out.WriteString(strings.Repeat("-", total) + "\n")
			}
		}
		return out.String()
	}
	for n, row := range rows[1:] {
		if n > 0 {
			out.WriteString("\n")
		}
		for i, cell := range row {
			if i > 0 {
				heading := ""
				if i < len(rows[0]) {
					heading = rows[0][i] + ": "
				}
				cell = "  " + heading + cell
			}
			out.WriteString(wrap(cell, width, "    ") + "\n")
		}
	}
	return out.String()
}
