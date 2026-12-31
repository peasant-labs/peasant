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
	problem, near := "the file is not valid YAML", ", near line "
	var typeErr *yaml.TypeError
	switch {
	case errors.As(err, &typeErr) && len(typeErr.Errors) > 0:
		text = typeErr.Errors[0]
		problem, near = "a setting has the wrong kind of value", " on line "
	case !strings.HasPrefix(text, "yaml: "):
		return fmt.Errorf("config: %w", err)
	}
	line, detail := yamlErrorLine(text)
	if typeErr != nil && strings.HasPrefix(detail, "mapping key ") {
		problem = "a setting is written twice, the second time"
	}
	if line > 0 {
		problem += near + strconv.Itoa(line)
	}
	return errors.New("config: " + problem)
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
