package redactchoice

import (
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	regexp "github.com/wasilibs/go-re2"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/redact"
)

// Secret is a password, key or token that one of Peasant's own rules found
// somewhere in a transcript, by its names only. It is redacted wherever it
// stands, also where no rule would know it.
type Secret struct {
	Text
	// In names what the rules matched where they found it, which can hold more
	// than the value. The person who leaves that in ends the secret.
	In []findings.Digest
}

// secretLength is the length from which a secret is redacted everywhere without
// asking.
const secretLength = 6

// IsNoWord reports whether a value cannot be ordinary text, so it can be
// redacted everywhere without asking: it is long enough, and has a letter and a
// digit. With symbols alone it can be a name, such as Europe/Berlin.
func IsNoWord(value string) bool {
	letter, digit := false, false
	for _, char := range value {
		letter = letter || unicode.IsLetter(char)
		digit = digit || unicode.IsDigit(char)
	}
	return letter && digit && utf8.RuneCountInString(value) >= secretLength
}

// secretIn finds the values in what a rule matches when that is more than the
// value, such as the name before it. The first group is the value.
var secretIn = map[string]*regexp.Regexp{
	"generic_api_key":            regexp.MustCompile(`[=:]\s*["']?([^\s"']+)`),
	"bearer_token":               regexp.MustCompile(`\s(\S+)$`),
	"basic_auth":                 regexp.MustCompile(`([^\s=:]+=*)$`),
	"basic_auth_uri":             regexp.MustCompile(`^://[^:]*:(.+)@$`),
	"access_code":                regexp.MustCompile(`([A-Za-z0-9-]+)$`),
	"azure_storage_key":          regexp.MustCompile(`^AccountKey=(.+)$`),
	"npm_auth_token":             regexp.MustCompile(`:_authToken=\s*([^\s"'\\]+)`),
	"authorization_token":        regexp.MustCompile(`\s(\S+)$`),
	"curl_user_password":         regexp.MustCompile(`^[^:]*:(.+)$`),
	"jwk_private_member":         regexp.MustCompile(`([A-Za-z0-9_-]+)$`),
	"cookie_header":              regexp.MustCompile(`(?:^|;\s*)[^=;\s]+=([^;]+)`),
	"telegram_bot_token":         regexp.MustCompile(`([0-9]+:[0-9A-Za-z_-]+)`),
	"artifactory_api_token":      regexp.MustCompile(`([A-Za-z0-9]+)`),
	"artifactory_password":       regexp.MustCompile(`([A-Za-z0-9]+)`),
	"mailchimp_api_key":          regexp.MustCompile(`^([0-9a-z]+-us[0-9]+)`),
	"aws_secret_key":             regexp.MustCompile(`^([A-Za-z0-9+/]+=*)`),
	"gitlab_pat":                 gitlabToken,
	"gitlab_runner_registration": gitlabToken,
	"gitlab_cicd":                gitlabToken,
	"gitlab_incoming_mail":       gitlabToken,
	"gitlab_trigger":             gitlabToken,
	"gitlab_agent":               gitlabToken,
	"gitlab_oauth_secret":        gitlabToken,
}

var gitlabToken = regexp.MustCompile(`^([A-Za-z0-9_-]+)`)

// shortestInside is the length from which a value is looked for elsewhere when it
// was only a part of what a rule matched.
const shortestInside = 4

// SecretValues returns the values in what a rule matched as a secret.
func SecretValues(rule, match string) (values []string) {
	match = Matched(match)
	inside, ok := secretIn[rule]
	if !ok {
		return []string{Plain(match)}
	}
	for _, found := range inside.FindAllStringSubmatch(match, -1) {
		if value := Plain(Matched(strings.Trim(found[1], `"'`))); utf8.RuneCountInString(value) >= shortestInside {
			values = append(values, value)
		}
	}
	return values
}

// secretRules are Peasant's own rules at the level that a publish uses.
var secretRules = sync.OnceValues(func() (redact.Redactor, error) {
	return redact.NewRedactor(redact.Standard, nil, redact.XDGPaths{})
})

// SecretsIn returns the secrets that Peasant's own rules find in the texts and
// that cannot be ordinary text.
func (k Key) SecretsIn(texts []string) (secrets []Secret, err error) {
	rules, err := secretRules()
	if err != nil {
		return nil, err
	}
	at := map[string]int{}
	for _, text := range texts {
		for _, match := range rules.Detect(text) {
			if match.Category != redact.CategorySecrets {
				continue
			}
			for _, value := range SecretValues(match.Rule, match.MatchedText) {
				if !IsNoWord(value) {
					continue
				}
				n, known := at[value]
				if !known {
					n, at[value] = len(secrets), len(secrets)
					secrets = append(secrets, Secret{Text: k.Text(value, false)})
				}
				if name := k.Name(Matched(match.MatchedText)); !slices.Contains(secrets[n].In, name) {
					secrets[n].In = append(secrets[n].In, name)
				}
			}
		}
	}
	return secrets, nil
}

// MergeSecrets makes one of each secret that was found more than once.
func MergeSecrets(found []Secret) (secrets []Secret) {
	at := map[findings.Digest]int{}
	for _, one := range found {
		n, known := at[one.Name]
		if !known {
			at[one.Name] = len(secrets)
			secrets = append(secrets, Secret{Text: one.Text, In: slices.Clone(one.In)})
			continue
		}
		for _, name := range one.In {
			if !slices.Contains(secrets[n].In, name) {
				secrets[n].In = append(secrets[n].In, name)
			}
		}
	}
	return secrets
}

// IsSecret reports whether a text is a secret that is redacted everywhere, and
// IsLeftSecret whether it is one that the person left in.
func (s Set) IsSecret(text string) bool     { return holdsName(s.Secrets, s.Key.Name(text)) }
func (s Set) IsLeftSecret(text string) bool { return holdsName(s.LeftSecrets, s.Key.Name(text)) }

func holdsName(texts []Text, name findings.Digest) bool {
	return slices.ContainsFunc(texts, func(one Text) bool { return one.Name == name })
}

// EndedBy reports whether the person left the secret in, by one of the names.
func (s Secret) EndedBy(left map[findings.Digest]bool) bool {
	return left[s.Name] || slices.ContainsFunc(s.In, func(name findings.Digest) bool { return left[name] })
}
