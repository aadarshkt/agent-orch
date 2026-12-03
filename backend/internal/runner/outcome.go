package runner

// Deciding whose fault a failed trial was. BUILD_GUIDE step 3.

import "fmt"

// `docker run` itself failed (bad image, daemon error), before the agent ran.
const (
	DockerRunFailed        = 125
	DockerCmdNotExecutable = 126
	DockerCmdNotFound      = 127
)

// Outcome is how a trial ended.
type Outcome struct {
	Status      string // succeeded | failed | cancelled
	FailureKind string // "" when it didn't fail; see db.Trial
	Error       string
	ExitCode    *int
}

// Exit is what the runner observed when a trial's sandbox stopped.
type Exit struct {
	Code           *int // nil when the agent never produced an exit code
	TimedOut       bool
	BudgetExceeded bool
	OOMKilled      bool
	SandboxError   string // we failed before or around the agent
}

// Classify maps what happened to an Outcome with the right FailureKind.
//
// Getting this wrong corrupts every benchmark: an image-pull failure scored
// as "model failed" makes a model look worse than it is. Rules:
//   - SandboxError -> infra
//   - BudgetExceeded -> budget, TimedOut -> timeout (budget wins if both)
//   - exit 125 -> infra; 126/127 -> infra too (the image's entrypoint is
//     broken, which is the harness author's bug, not the model's)
//   - OOMKilled -> agent (the agent's process used the memory), with an error
//     message that says so
//   - 0 -> succeeded; any other code -> agent
func Classify(e Exit) Outcome {
	failed := func(kind, msg string) Outcome {
		return Outcome{Status: "failed", FailureKind: kind, Error: msg, ExitCode: e.Code}
	}
	switch {
	case e.SandboxError != "":
		return failed("infra", e.SandboxError)
	case e.BudgetExceeded:
		return failed("budget", "the trial spent its budget")
	case e.TimedOut:
		return failed("timeout", "the trial ran past its time limit")
	case e.Code == nil:
		// No exit code and no other explanation: we lost track of the
		// agent, which is on us, not the model.
		return failed("infra", "the sandbox stopped without an exit code")
	}
	code := *e.Code
	switch {
	case code == DockerRunFailed:
		return failed("infra", "docker run failed before the agent started (exit 125: bad image, pull or daemon error)")
	case code == DockerCmdNotExecutable || code == DockerCmdNotFound:
		return failed("infra", fmt.Sprintf("the image's command could not run (exit %d): a broken harness, not a model failure", code))
	case e.OOMKilled:
		return failed("agent", fmt.Sprintf("the agent ran out of memory and was killed (exit %d)", code))
	case code == 0:
		return Outcome{Status: "succeeded", ExitCode: e.Code}
	}
	return failed("agent", fmt.Sprintf("the agent exited with code %d", code))
}
