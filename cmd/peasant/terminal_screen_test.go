package main

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// screenText replays what an inline program wrote to a terminal and returns the
// text the terminal then shows. The renderer rewrites only the cells that
// change, so a phrase on the screen need not be in the output in one piece.
// Rows are not limited to a window: scrolled-off rows stay in the text.
func screenText(output string) string {
	var rows [][]rune
	row, column := 0, 0
	line := func() []rune {
		for len(rows) <= row {
			rows = append(rows, nil)
		}
		return rows[row]
	}
	put := func(char rune) {
		cells := line()
		for len(cells) <= column {
			cells = append(cells, ' ')
		}
		cells[column] = char
		rows[row] = cells
	}
	parser := ansi.NewParser()
	var state byte
	for len(output) > 0 {
		sequence, width, n, next := ansi.DecodeSequence(output, state, parser)
		state, output = next, output[n:]
		if width > 0 {
			put([]rune(sequence)[0])
			column += width
			continue
		}
		switch sequence {
		case "\r":
			column = 0
			continue
		case "\n":
			row++
			continue
		case "\b":
			column = max(column-1, 0)
			continue
		case "\t":
			column = (column/8 + 1) * 8
			continue
		}
		command := ansi.Cmd(parser.Command())
		if !strings.HasPrefix(sequence, "\x1b[") || command.Prefix() != 0 || command.Intermediate() != 0 {
			continue
		}
		count, _ := parser.Param(0, 1)
		count = max(count, 1)
		mode, _ := parser.Param(0, 0)
		switch command.Final() {
		case 'A':
			row = max(row-count, 0)
		case 'B':
			row += count
		case 'C':
			column += count
		case 'D':
			column = max(column-count, 0)
		case 'G':
			column = count - 1
		case 'I':
			column = (column/8 + count) * 8
		case 'Z':
			column = max((column+7)/8-count, 0) * 8
		case 'X':
			cells := line()
			for at := column; at < min(column+count, len(cells)); at++ {
				cells[at] = ' '
			}
		case 'K', 'J':
			if mode != 0 {
				continue
			}
			rows[row] = line()[:min(column, len(line()))]
			if command.Final() == 'J' {
				rows = rows[:row+1]
			}
		}
	}
	shown := make([]string, len(rows))
	for i, cells := range rows {
		shown[i] = strings.TrimRight(string(cells), " ")
	}
	return strings.Join(shown, "\n")
}
