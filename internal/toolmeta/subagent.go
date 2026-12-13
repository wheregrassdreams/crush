package toolmeta

import "strings"

// SubagentState is a subagent's state as agent_status reports it.
type SubagentState string

const (
	SubagentRunning     SubagentState = "running"
	SubagentStopping    SubagentState = "stopping"
	SubagentFinished    SubagentState = "finished"
	SubagentFailed      SubagentState = "failed"
	SubagentStopped     SubagentState = "stopped"
	SubagentInterrupted SubagentState = "interrupted"
)

type AgentParams struct {
	Prompt string `json:"prompt" description:"The task for the agent to perform"`
	Access string `json:"access,omitempty" description:"\"read\" (default) for a subagent that can only inspect the codebase, or \"write\" for one that can also edit files"`
}

type AgentDispatchParams struct {
	Prompt string `json:"prompt" description:"The task for the subagent to perform"`
	Label  string `json:"label" description:"A short label for this subagent's scope; the result returns the name to address it by"`
	Access string `json:"access,omitempty" description:"\"read\" (default) for a subagent that can only inspect the codebase, or \"write\" for one that can also edit files"`

	// Model override. When none of these is given the subagent runs on the
	// session's subagent model with its configured settings.
	Model     string `json:"model,omitempty" description:"The model ID for this subagent, as used by the provider API. Omit provider to use the parent agent's provider. Other settings default to the model's own"`
	Provider  string `json:"provider,omitempty" description:"The provider ID for the overridden model; requires model. Defaults to the parent agent's provider when only model is given"`
	Reasoning string `json:"reasoning,omitempty" description:"How hard the subagent reasons: one of the values listed in brackets after its model. Defaults to the model's own"`
}

// AgentSendResponseMetadata tells the UI which subagent a message went to,
// and whether it restarted a finished one, so the transcript can show that
// subagent as working again.
type AgentSendResponseMetadata struct {
	Label    string `json:"label"`
	Reopened bool   `json:"reopened,omitempty"`
	// Set when the message moved the subagent to another model, so a
	// restart resumes it there.
	Model     string `json:"model,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	RunModel  string `json:"run_model,omitempty"`
}

// AgentDispatchResponseMetadata records a started dispatch's override as the
// call asked for it, with the provider resolved, so a resume after restart
// runs on the same provider whatever the session's model is by then.
type AgentDispatchResponseMetadata struct {
	Label     string `json:"label"`
	Model     string `json:"model,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	// RunModel is provider/model for display; rehydration ignores it.
	RunModel string `json:"run_model,omitempty"`
}

type AgentSendParams struct {
	Label   string `json:"label" description:"The name of the subagent to send to, as returned when it was created"`
	Message string `json:"message" description:"The message to deliver to that subagent"`

	// Model switch, for a subagent that is not running. Same meaning as on
	// agent_dispatch; the subagent keeps its session.
	Model     string `json:"model,omitempty" description:"Move the subagent to this model before delivering, keeping its session. Only for a subagent that is not running. Same IDs as agent_dispatch's model list"`
	Provider  string `json:"provider,omitempty" description:"The provider ID for model; requires model. Defaults to the parent agent's provider"`
	Reasoning string `json:"reasoning,omitempty" description:"How hard the subagent reasons on its new model: one of the values in agent_dispatch's model list"`
}

// SwitchesModel reports whether a message asks to move the subagent to
// another model.
func (p AgentSendParams) SwitchesModel() bool {
	return strings.TrimSpace(p.Model) != "" || strings.TrimSpace(p.Provider) != "" || strings.TrimSpace(p.Reasoning) != ""
}

type AgentStopParams struct {
	Label  string `json:"label" description:"The name of the subagent to stop, as returned when it was created"`
	Reason string `json:"reason,omitempty" description:"Why it is being stopped; recorded in its report"`
}

type AgentStatusParams struct {
	Label string `json:"label,omitempty" description:"The name of one subagent, to show only its detail: its task, recent tool calls, and latest output. Omit to list every subagent in this session"`
}

// AgentBackgroundMetadata marks a blocking subagent tool result as handed
// off to the background. The parent transcript carries it so the subagent
// can be replayed as a running dispatch: shown by agent_status, reconciled
// after a restart, and reached by agent_send and agent_stop.
type AgentBackgroundMetadata struct {
	Label        string `json:"label"`
	Backgrounded bool   `json:"backgrounded"`
	Access       string `json:"access,omitempty"`
	Task         string `json:"task,omitempty"`
}

// AgentStatusResponseMetadata lets the UI draw agent_status results as rows.
type AgentStatusResponseMetadata struct {
	Agents []AgentStatusSummary `json:"agents"`
}

// AgentStatusSummary is one subagent's state, as agent_status reports it.
type AgentStatusSummary struct {
	Label     string        `json:"label"`
	State     SubagentState `json:"state"`
	Detail    string        `json:"detail,omitempty"` // Stop reason.
	Timing    string        `json:"timing,omitempty"` // "for 2m" or "5m ago".
	Access    string        `json:"access"`
	ToolCalls int           `json:"tool_calls"`
	Cost      float64       `json:"cost,omitempty"`
}

// SubagentFirstName pairs the ASCII key a model types with the accented form
// a person reads.
type SubagentFirstName struct {
	Key     string
	Display string
}

// SubagentFirstNames are borrowed from charmbracelet/creeper.
var SubagentFirstNames = []SubagentFirstName{
	{"akiko", "Akiko"},
	{"andre", "André"},
	{"amy", "Amy"},
	{"alejandra", "Alejandra"},
	{"alexander", "Alexander"},
	{"athena", "Athena"},
	{"benedict", "Benedict"},
	{"benoit", "Benoît"},
	{"betty", "Betty"},
	{"bianca", "Bianca"},
	{"bjorn", "Björn"},
	{"boris", "Boris"},
	{"candice", "Candice"},
	{"candy", "Candy"},
	{"celeste", "Céleste"},
	{"carlos", "Carlos"},
	{"chuck", "Chuck"},
	{"cindy", "Cindy"},
	{"cleo", "Cleo"},
	{"connie", "Connie"},
	{"constance", "Constance"},
	{"domina", "Domina"},
	{"enzo", "Enzo"},
	{"emily", "Emily"},
	{"felipe", "Felipe"},
	{"francis", "Francis"},
	{"freddy", "Freddy"},
	{"geraldo", "Geraldo"},
	{"gunnar", "Gunnar"},
	{"gustavo", "Gustavo"},
	{"jacopo", "Jacopo"},
	{"jan", "Jan"},
	{"javier", "Javier"},
	{"joakim", "Joakim"},
	{"karen", "Karen"},
	{"kieran", "Kieran"},
	{"linda", "Linda"},
	{"luka", "Luka"},
	{"madeline", "Madeline"},
	{"maria", "María"},
	{"massimo", "Massimo"},
	{"mateus", "Mateus"},
	{"nancy", "Nancy"},
	{"noemie", "Noémie"},
	{"mindy", "Mindy"},
	{"nicolas", "Nícolas"},
	{"paulo", "Paulo"},
	{"pepper", "Pepper"},
	{"rafael", "Rafael"},
	{"roberto", "Roberto"},
	{"sarah", "Sarah"},
	{"sasha", "Sasha"},
	{"saskia", "Saskia"},
	{"simon", "Simon"},
	{"sofia", "Sofía"},
	{"tiago", "Tiago"},
	{"valentina", "Valentina"},
	{"xochitl", "Xóchitl"},
}

// SplitSubagentName splits a generated name into its first-name entry and
// label. The third result reports whether a known first name was found.
func SplitSubagentName(name string) (SubagentFirstName, string, bool) {
	for _, first := range SubagentFirstNames {
		if rest, ok := strings.CutPrefix(name, first.Key+"-"); ok && rest != "" {
			return first, rest, true
		}
	}
	return SubagentFirstName{}, name, false
}

// SubagentDisplayName splits a subagent's name into its accented first name
// and its label. A label without a first name comes back with first empty.
func SubagentDisplayName(name string) (first, label string) {
	f, label, _ := SplitSubagentName(name)
	return f.Display, label
}
