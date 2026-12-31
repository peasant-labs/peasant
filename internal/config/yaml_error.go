package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// yamlError says where the configuration file cannot be read. The parser's own
// text quotes the file, and the file can hold the words the person wants hidden,
// so only the line number is kept. An error that a setting's own decoder wrote
// is returned as it is.
func yamlError(err error) error {
	text := err.Error()
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) || len(typeErr.Errors) == 0 {
		if !strings.HasPrefix(text, "yaml: ") {
			return fmt.Errorf("config: %w", err)
		}
		line, _ := yamlErrorLine(text)
		return unreadableFile(line)
	}
	problem := "a setting has the wrong kind of value"
	line, detail := yamlErrorLine(typeErr.Errors[0])
	if strings.HasPrefix(detail, "mapping key ") {
		problem = "a setting is written twice, the second time"
	}
	if line > 0 {
		problem += " on line " + strconv.Itoa(line)
	}
	return errors.New("config: " + problem)
}

// unreadableFile says that a settings file, YAML or TOML, does not parse. line is
// 0 when the parser names none.
func unreadableFile(line int) error {
	if line == 0 {
		return errors.New("config: Peasant can't read the file. There's a typo in it")
	}
	return fmt.Errorf("config: Peasant can't read the file. There's a typo near line %d", line)
}

// yamlErrorLine splits "line 3: ..." of a YAML error. The line is 0 when the
// error names none.
func yamlErrorLine(text string) (line int, detail string) {
	text = strings.TrimPrefix(text, "yaml: ")
	rest, named := strings.CutPrefix(text, "line ")
	number, detail, split := strings.Cut(rest, ": ")
	line, err := strconv.Atoi(number)
	if !named || !split || err != nil {
		return 0, text
	}
	return line, detail
}
