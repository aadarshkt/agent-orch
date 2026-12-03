// Package spec holds the specs for the pieces of the platform that are
// built step by step (docs/BUILD_GUIDE.md). Each file is named for the
// milestone it checks:
//
//	m1_tenancy_test.go   API keys, secrets, tenant isolation at the API
//	m2_expand_test.go    experiment expansion and fingerprints
//	m3_trial_test.go     harness env, failure classification, sandbox policy
//	m4_lease_test.go     leases (Postgres; needs TEST_DATABASE_URL)
//	m5_gateway_test.go   the LLM gateway and pricing
//	m6_grader_test.go    the command grader
//
// Run them from backend/:
//
//	go test ./spec/ -v
//
// A spec whose code is still a stub reports SKIP with the step that builds
// it; once the code exists it passes or fails for real (see
// internal/spectest). The specs are the minimum, not the whole job: add your
// own tests next to the code.
package spec
