package main

import "github.com/peasant-labs/peasant/internal/ingest"

func ingestVersions(harness string) ingest.HarvesterVersions {
	return ingest.HarvesterVersionRegistry[ingest.Harness(harness)]
}
