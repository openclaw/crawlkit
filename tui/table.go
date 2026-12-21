package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func renderStyledTable(columns []tableColumn, rows []tableRow, offset, height, width int, headerColor string, styleForRow func(index int) lipgloss.Style) string {
	height = max(1, height)
	width = max(1, width)
	lines := make([]string, 0, height+1)
	lines = append(lines, renderTableHeader(columns, width, headerColor))
	for line := 0; line < height; line++ {
		index := offset + line
		if index < 0 || index >= len(rows) {
			lines = append(lines, lipgloss.NewStyle().Width(width).Render(""))
			continue
		}
		lines = append(lines, renderTableRow(columns, rows[index], width, styleForRow(index)))
	}
	return strings.Join(lines, "\n")
}

func renderTableHeader(columns []tableColumn, width int, headerColor string) string {
	values := make(tableRow, 0, len(columns))
	for _, column := range columns {
		values = append(values, column.Title)
	}
	line := truncateCells(renderTableCells(columns, values), width)
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(headerColor)).Width(width).Render(line)
}

func renderTableRow(columns []tableColumn, row tableRow, width int, rowStyle lipgloss.Style) string {
	line := truncateCells(renderTableCells(columns, row), width)
	return rowStyle.Width(width).Render(line)
}

func renderTableCells(columns []tableColumn, row tableRow) string {
	cells := make([]string, 0, min(len(columns), len(row)))
	for index, value := range row {
		if index >= len(columns) || columns[index].Width <= 0 {
			continue
		}
		column := columns[index]
		cells = append(cells, padCells(truncateCells(value, column.Width), column.Width))
	}
	return strings.Join(cells, " ")
}

func messageTableRow(columns []tableColumn, message string) tableRow {
	row := make(tableRow, len(columns))
	if len(row) > 0 {
		row[len(row)-1] = message
	}
	return row
}

func (m model) groupTableRows(columns []tableColumn) []tableRow {
	if len(m.groups) == 0 {
		return nil
	}
	rows := make([]tableRow, 0, len(m.groups))
	for _, group := range m.groups {
		row := make(tableRow, 0, len(columns))
		for _, column := range columns {
			switch column.Key {
			case "kind":
				row = append(row, group.Kind)
			case "count":
				row = append(row, fmt.Sprintf("%d", group.Count))
			case "time":
				row = append(row, groupTimeForColumn(group.Latest, column.Width))
			case "age":
				row = append(row, ageFromTimestamp(group.Latest))
			case "scope":
				row = append(row, group.Scope)
			default:
				row = append(row, group.Title)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func (m model) memberTableRows(columns []tableColumn, contextRows []contextRow) []tableRow {
	rows := make([]tableRow, 0, len(contextRows))
	for _, contextRow := range contextRows {
		if !contextRow.Selectable {
			rows = append(rows, messageTableRow(columns, contextRow.Label))
			continue
		}
		if contextRow.ItemIndex < 0 || contextRow.ItemIndex >= len(m.items) {
			continue
		}
		item := m.items[contextRow.ItemIndex]
		title := displayRowTitle(item.Title)
		if item.Depth > 0 {
			title = strings.Repeat("  ", min(item.Depth, 6)) + "-> " + title
		}
		row := make(tableRow, 0, len(columns))
		for _, column := range columns {
			switch column.Key {
			case "kind":
				row = append(row, rowKind(item))
			case "time":
				row = append(row, rowTimeForColumn(item, column.Width))
			case "age":
				row = append(row, rowAge(item))
			case "container":
				row = append(row, rowWhere(item))
			case "author":
				row = append(row, itemAuthor(item))
			case "relation":
				row = append(row, chatRelationForColumn(item, column.Width))
			default:
				row = append(row, title)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func withTitleColumn(columns []tableColumn, width int, label string, active bool) []tableColumn {
	for _, column := range columns {
		width -= column.Width + 1
	}
	return append(columns, tableColumn{Key: "title", Title: activeLabel(label, active), Width: max(1, width)})
}

func (m model) groupColumns(width int) []tableColumn {
	width = max(24, width)
	active := m.sortMode
	count := activeLabel(m.groupCountLabel(width), active == sortCount)
	columns := make([]tableColumn, 0, 6)
	if width < 68 {
		countWidth := 3
		if active == sortCount {
			countWidth++
		}
		columns = append(columns, tableColumn{Key: "count", Title: count, Width: countWidth})
		if width >= 36 {
			columns = append(columns, tableColumn{Key: "time", Title: activeTimeLabel("date", active), Width: 5})
		}
		columns = append(columns, tableColumn{Key: "age", Title: activeTimeLabel("age", active), Width: 4})
	} else {
		columns = append(columns,
			tableColumn{Key: "kind", Title: activeLabel("kind", active == sortKind), Width: clampInt(width/8, 6, 10)},
			tableColumn{Key: "count", Title: count, Width: clampInt(width/12, 4, 7)},
			tableColumn{Key: "time", Title: activeTimeLabel("latest", active), Width: clampInt(width/5, 12, 18)},
			tableColumn{Key: "age", Title: activeTimeLabel("age", active), Width: clampInt(width/16, 4, 7)},
		)
		if m.shouldShowGroupScopeColumn() {
			columns = append(columns, tableColumn{Key: "scope", Title: activeLabel("scope", active == sortScope), Width: clampInt(width/7, 8, 16)})
		}
	}
	title := groupModeLabel(m.layoutPreset, m.groupMode)
	return withTitleColumn(columns, width, title, active == sortTitle || active == sortContainer || active == sortAuthor)
}

func (m model) shouldShowGroupScopeColumn() bool {
	seen := map[string]struct{}{}
	for _, group := range m.groups {
		scope := strings.TrimSpace(group.Scope)
		if scope == "" {
			continue
		}
		seen[strings.ToLower(scope)] = struct{}{}
		if m.layoutPreset != LayoutChat || len(seen) > 1 {
			return true
		}
	}
	return false
}

func (m model) groupCountLabel(width int) string {
	label := "row"
	switch m.layoutPreset {
	case LayoutChat:
		label = "msg"
	case LayoutDocument:
		label = "doc"
	}
	if width >= 68 {
		return label + "s"
	}
	return label
}

func (m model) memberColumns(width int) []tableColumn {
	width = max(24, width)
	active := m.memberSortMode
	short := width < 54
	timeWidth, ageWidth := 5, 4
	timeLabel := m.memberTimeLabel()
	if !short {
		timeWidth, ageWidth = clampInt(width/6, 10, 16), clampInt(width/16, 4, 7)
		if m.layoutPreset == LayoutDocument {
			timeLabel = "updated"
		}
	}
	kind := tableColumn{Key: "kind", Title: activeLabel("kind", active == sortKind), Width: clampInt(width/10, 5, 10)}
	columns := make([]tableColumn, 0, 5)
	if !short && m.layoutPreset == LayoutDocument {
		columns = append(columns, kind)
	}
	columns = append(columns, tableColumn{Key: "time", Title: activeTimeLabel(timeLabel, active), Width: timeWidth})
	if width < 34 {
		return withTitleColumn(columns, width, "title", active == sortTitle)
	}
	columns = append(columns, tableColumn{Key: "age", Title: activeTimeLabel("age", active), Width: ageWidth})
	switch {
	case m.layoutPreset == LayoutDocument && short:
		kind.Width = clampInt(width/7, 5, 9)
		columns = append(columns, kind)
	case m.layoutPreset == LayoutDocument:
		columns = append(columns, tableColumn{Key: "container", Title: activeLabel("where", active == sortContainer || active == sortScope), Width: clampInt(width/5, 10, 22)})
	default:
		relation := tableColumn{Key: "relation", Title: "type", Width: 5}
		authorWidth := clampInt(width/7, 8, 18)
		if short {
			relation.Title, relation.Width = "rel", 3
			authorWidth = clampInt(width/7, 5, 9)
		}
		columns = append(columns, relation, tableColumn{Key: "author", Title: activeLabel("who", active == sortAuthor), Width: authorWidth})
	}
	return withTitleColumn(columns, width, "title", active == sortTitle)
}

func (m model) memberTimeLabel() string {
	if m.layoutPreset == LayoutDocument {
		return "date"
	}
	return "time"
}

func activeLabel(label string, active bool) string {
	if active {
		return label + "*"
	}
	return label
}

func activeTimeLabel(label string, active sortMode) string {
	switch active {
	case sortNewest:
		return label + "-"
	case sortOldest:
		return label + "+"
	default:
		return label
	}
}

func columnLeftEdge(columns []tableColumn, index int) int {
	left := 0
	for i := 0; i < index && i < len(columns); i++ {
		left += columns[i].Width + 1
	}
	return left
}

func columnRightEdge(columns []tableColumn, index int) int {
	if index < 0 || index >= len(columns) {
		return 0
	}
	return columnLeftEdge(columns, index) + columns[index].Width
}

func columnAt(columns []tableColumn, x int) tableColumn {
	if len(columns) == 0 {
		return tableColumn{}
	}
	for index, column := range columns {
		if x < columnRightEdge(columns, index) {
			return column
		}
	}
	return columns[len(columns)-1]
}

func displayRowTitle(title string) string {
	if rendered := renderInlineMarkdown(title); rendered != "" {
		return compactTitle(rendered)
	}
	return compactTitle(title)
}

func headerSortMode(column tableColumn, active sortMode) sortMode {
	switch column.Key {
	case "kind":
		return sortKind
	case "count":
		return sortCount
	case "time", "age":
		if active == sortNewest {
			return sortOldest
		}
		return sortNewest
	case "scope":
		return sortScope
	case "container":
		return sortContainer
	case "author":
		return sortAuthor
	default:
		return sortTitle
	}
}

func (m *model) sortGroupsFromHeader(x, width int) {
	m.setSortMode(headerSortMode(columnAt(m.groupColumns(width), x), m.sortMode))
}

func (m *model) sortMembersFromHeader(x, width int) {
	m.setMemberSortMode(headerSortMode(columnAt(m.memberColumns(width), x), m.memberSortMode))
}
