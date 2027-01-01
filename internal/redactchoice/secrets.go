package redactchoice

import (
	"encoding/base64"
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

// tokenLength is the length from which a value of a rule that also matches
// ordinary settings is taken for one that a program made.
const tokenLength = 16

var (
	// madeByProgram is a run of letters and digits in which a letter follows a
	// digit. Words and versions, such as us-east-1 and python3, have none.
	madeByProgram = regexp.MustCompile(`[0-9][A-Za-z]`)
	alphanumeric  = regexp.MustCompile(`[A-Za-z0-9]{8,}`)
	compactTime   = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z?$`)
	// tokenName ends what stands before a value that is named a token.
	tokenName = regexp.MustCompile(`(?i)token(?:\\*["'])?(?::=|[=:\s])\s*(?:\\*["'])?$`)
)

// isToken reports whether a value is long and random, like one that a program
// made.
func isToken(value string) bool {
	return len(value) >= tokenLength && slices.ContainsFunc(alphanumeric.FindAllString(value, -1), func(run string) bool {
		return madeByProgram.MatchString(run) && !compactTime.MatchString(run)
	})
}

// isAccount reports whether a value is the encoded name and password of a
// request.
func isAccount(value string) bool {
	decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
	return err == nil && utf8.Valid(decoded) && strings.Contains(string(decoded), ":")
}

// spreads reports whether a value that a rule matched is redacted everywhere
// without asking. before is what stands before the match. Some rules know a value
// only by a word beside it, and match ordinary settings too: the region in a
// cookie, or a word after "Basic auth:". Of those it has to look like a secret.
func spreads(rule, value, before string) bool {
	if !IsNoWord(value) {
		return false
	}
	switch rule {
	case "cookie_header", "generic_api_key", "bearer_token", "authorization_token":
		return isToken(value)
	case "basic_auth":
		return isAccount(value)
	case "access_code":
		return strings.ToUpper(value) == value
	case "key_name_secret", "url_query_secret":
		return !tokenName.MatchString(before) || isToken(value)
	}
	return true
}

// aloneLength is the length below which a secret is only redacted without asking
// where it stands alone. A shorter one can be a part of a longer word, such as
// the digest of a commit.
const aloneLength = 8

// standsAlone reports whether no letter and no digit is directly beside a place
// in a text.
func standsAlone(text string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	after, _ := utf8.DecodeRuneInString(text[end:])
	return !isLetterOrDigit(before) && !isLetterOrDigit(after)
}

func isLetterOrDigit(char rune) bool { return unicode.IsLetter(char) || unicode.IsDigit(char) }

// IsShort reports whether a secret is so short that it is only redacted without
// asking where it stands alone.
func (t Text) IsShort() bool {
	return slices.ContainsFunc(t.Forms, func(mark Mark) bool { return mark.Length < aloneLength })
}

// HoldsSecret reports whether a text holds a secret where it is redacted without
// asking.
func (k Key) HoldsSecret(text string, secret Text) bool {
	finder := newFinder(k, []Text{secret})
	finder.secrets = true
	return len(finder.find(text)) > 0
}

// InsideWord stands for the rule of a short secret that the person left in inside
// longer words. Where it stands alone it stays redacted.
const InsideWord = "inside a word"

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

// secretSpans returns where the values are in what a rule matched as a secret.
func secretSpans(rule, match string) (values []span) {
	match = Matched(match)
	inside, ok := secretIn[rule]
	if !ok {
		return []span{{0, len(match)}}
	}
	for _, found := range inside.FindAllStringSubmatchIndex(match, -1) {
		value := span{found[2], found[3]}
		for value.start < value.end && strings.IndexByte(`"'`, match[value.start]) >= 0 {
			value.start++
		}
		for value.start < value.end && strings.IndexByte(`"'`, match[value.end-1]) >= 0 {
			value.end--
		}
		value.end = value.start + len(Matched(match[value.start:value.end]))
		values = append(values, value)
	}
	return values
}

// SecretValues returns the values in what a rule matched as a secret.
func SecretValues(rule, match string) (values []string) {
	_, inside := secretIn[rule]
	for _, at := range secretSpans(rule, match) {
		if value := Plain(match[at.start:at.end]); !inside || utf8.RuneCountInString(value) >= shortestInside {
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
				if !spreads(match.Rule, value, text[:match.Offset]) {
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
