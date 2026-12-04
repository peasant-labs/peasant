package ingest

import "github.com/peasant-labs/peasant/internal/indexformat"

type antigravityCLIRecordType string

const (
	antigravityCLIRecordUserInput       antigravityCLIRecordType = "USER_INPUT"
	antigravityCLIRecordPlannerResponse antigravityCLIRecordType = "PLANNER_RESPONSE"
	antigravityCLIRecordGeneric         antigravityCLIRecordType = "GENERIC"
	antigravityCLIRecordSystemMessage   antigravityCLIRecordType = "SYSTEM_MESSAGE"
	antigravityCLIRecordCheckpoint      antigravityCLIRecordType = "CHECKPOINT"
	antigravityCLIRecordErrorMessage    antigravityCLIRecordType = "ERROR_MESSAGE"
)

func antigravityCLIStrictRecordKinds() []antigravityCLIRecordType {
	return []antigravityCLIRecordType{
		antigravityCLIRecordUserInput,
		antigravityCLIRecordPlannerResponse,
		antigravityCLIRecordGeneric,
		antigravityCLIRecordSystemMessage,
		antigravityCLIRecordCheckpoint,
		antigravityCLIRecordErrorMessage,
	}
}

func parseAntigravityCLIRecordType(raw string) (antigravityCLIRecordType, bool) {
	for _, kind := range antigravityCLIStrictRecordKinds() {
		if raw == string(kind) {
			return kind, true
		}
	}
	return "", false
}

func isKnownAntigravityCLIRecordKind(raw string) bool {
	_, ok := parseAntigravityCLIRecordType(raw)
	return ok
}

var antigravityCLIVocabulary = recordKindAdapterVocabulary{
	Harness: HarnessAntigravityCLI,
	Inventories: []recordKindInventoryDeclaration{
		{
			Context:   RecordKindRetained,
			Namespace: "record",
			Sources: []RecordKindSource{
				recordKindSource("antigravity_cli_vocabulary.go", "antigravityCLIStrictRecordKinds"),
				recordKindSwitchSource("antigravity_cli_indexer.go", "antigravityCLIParseAssembly.applyRecord", "recordType"),
			},
			Rules: []recordKindRule{
				recordKindLiteral(string(antigravityCLIRecordUserInput), indexformat.OutcomeText),
				recordKindLiteral(string(antigravityCLIRecordPlannerResponse), indexformat.OutcomeText),
				recordKindLiteral(string(antigravityCLIRecordGeneric), indexformat.OutcomeToolResult),
				recordKindLiteral(string(antigravityCLIRecordSystemMessage), indexformat.OutcomeText),
				recordKindLiteral(string(antigravityCLIRecordCheckpoint), indexformat.OutcomeIgnored),
				recordKindLiteral(string(antigravityCLIRecordErrorMessage), indexformat.OutcomeText),
			},
			Production: func() recordKindProductionSet {
				return recordKindProductionLiterals(antigravityCLIStrictRecordKinds())
			},
		},
	},
}
