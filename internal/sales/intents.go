package sales

import (
	"encoding/json"
	"fmt"
	"sort"

	"t10-finetune/internal/toolschema"
)

// Tier is the risk tier code applies to a proposed mutation (PRD §6.2). The model never
// sets it: a label carries no tier.
type Tier string

// Tiers.
const (
	TierWrite         Tier = "write"          // written, then told
	TierAskFirst      Tier = "ask_first"      // clarify card; nothing written until the rep picks
	TierAlwaysConfirm Tier = "always_confirm" // anything another person receives
	TierNoWrite       Tier = "no_write"       // lookups and chit-chat
)

// Intent is one of the fixed capture intents.
type Intent struct {
	Name    string
	Tier    Tier
	Example string
	// Needs lists what a mutation of this intent must name ("deal_id", "stakeholder_id",
	// or a field such as "fields.dimension").
	Needs []string
	// Means explains the intent in plain words for the extractor prompt (Chinese).
	Means string
}

// Intents are the 12 capture intents of PRD §6.2 with their default tiers. They are the same
// for every company; a pack cannot add one or lower a tier.
var Intents = []Intent{
	{"LogAction", TierWrite, "见着王校长了，很满意", []string{"deal_id", "fields.action_type"}, "做了一个销售动作（见面、电话、拜访）"},
	{"CloseTask", TierWrite, "卫健委又改到下周了", []string{"deal_id", "fields.task_status"}, "一个待办办完了、改期了或不做了"},
	{"UpdateDimension", TierWrite, "预算批了，320 万", []string{"deal_id", "fields.dimension", "fields.dimension_state"}, "了解到的情况推进了某个单子的评分维度"},
	{"UpdatePerson", TierWrite, "他女儿今年高考", []string{"stakeholder_id", "fields.person_field", "fields.value"}, "关于某人的个人信息，不需要单子"},
	{"UpsertStakeholder", TierAskFirst, "信息中心新来个刘主任", []string{"fields.name", "fields.title"}, "客户那边出现了新的关键人"},
	{"FactChange", TierAskFirst, "新疆那边说今年没预算了", []string{"fields.change"}, "情况变了：人走了、预算砍了、对手进来了"},
	{"StageEvent", TierAskFirst, "濮阳合同签了", []string{"deal_id", "fields.stage"}, "单子中标、签约、丢了或暂缓"},
	{"CreateTodo", TierWrite, "下午再去趟大数据局", []string{"fields.task", "due_date"}, "新的待办或改今天的计划"},
	{"DraftCollabTicket", TierAlwaysConfirm, "下周二要个售前讲等保", []string{"fields.task", "due_date"}, "找内部支持（售前、报价、法务），会发给同事"},
	{"Correct", TierWrite, "不是张主任，是李科长", []string{"stakeholder_id", "fields.corrects_stakeholder_id"}, "更正之前记录里的人，同时学会别名"},
	{"Ask", TierNoWrite, "这单还缺什么？", []string{"fields.value"}, "查询或请教，不写台账"},
	{"ChitChat_NoOp", TierNoWrite, "你好", nil, "打招呼或闲聊，不写台账"},
}

// IntentByName returns an intent.
func IntentByName(name string) (Intent, bool) {
	for _, i := range Intents {
		if i.Name == name {
			return i, true
		}
	}
	return Intent{}, false
}

// IntentNames lists the intent names in table order.
func IntentNames() []string {
	out := make([]string, len(Intents))
	for i, in := range Intents {
		out[i] = in.Name
	}
	return out
}

// Task statuses for CloseTask, fact changes for FactChange, and question reasons.
var (
	TaskStatuses = []string{"done", "rescheduled", "dropped"}
	FactChanges  = []string{"person_left", "role_changed", "budget_cut", "competitor_entered", "other"}
	DimStates    = []string{"half", "full", "unknown"}
	QuestionWhy  = []string{"ambiguous_person", "ambiguous_deal", "unknown_person", "unknown_deal", "unclear"}
	ToolName     = "propose_mutations"
	HarnessName  = "sales-extractor"
)

// Label is the arguments of one propose_mutations call: what the extractor should propose
// for an utterance. It never carries a tier.
type Label struct {
	Mutations []Mutation `json:"mutations"`
	Question  *Question  `json:"question,omitempty"`
}

// Mutation is one proposed ledger change.
type Mutation struct {
	Intent        string            `json:"intent"`
	DealID        string            `json:"deal_id,omitempty"`
	StakeholderID string            `json:"stakeholder_id,omitempty"`
	Fields        map[string]string `json:"fields,omitempty"`
	Evidence      string            `json:"evidence"`
	DueDate       string            `json:"due_date,omitempty"`    // YYYY-MM-DD
	OccurredAt    string            `json:"occurred_at,omitempty"` // YYYY-MM-DD or RFC 3339
}

// Question is the one clarifying question an utterance may need.
type Question struct {
	Text    string   `json:"text"`
	Reason  string   `json:"reason"`
	Options []string `json:"options,omitempty"`
}

// ToolDefinition is a propose_mutations tool definition: name, description and JSON Schema.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// ToolDef builds the propose_mutations tool for a pack version. Its enums come from the
// pack, so every pack version is its own tool set. There is no tier anywhere in it.
func ToolDef(p *Pack) ToolDefinition {
	ids := func(n int, f func(int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	var crit []string
	for _, m := range p.Markers {
		for _, c := range m.Criteria {
			crit = append(crit, c.ID)
		}
	}
	str := map[string]any{"type": "string"}
	enum := func(vals []string, desc string) map[string]any {
		v := append([]string{}, vals...)
		return map[string]any{"type": "string", "enum": v, "description": desc}
	}
	grades := ids(len(p.EvidenceGrades), func(i int) string { return p.EvidenceGrades[i].ID })
	fields := map[string]any{
		"action_type":             enum(p.ActionTypes, "the pack's sales action"),
		"dimension":               enum(ids(len(p.Dimensions), func(i int) string { return p.Dimensions[i].ID }), "a dimension id from the pack"),
		"dimension_state":         enum(DimStates, "how far the dimension is now known, per its rubric"),
		"marker":                  enum(ids(len(p.Markers), func(i int) string { return p.Markers[i].ID }), "a relationship marker"),
		"criterion":               enum(crit, "a marker criterion the utterance is evidence for"),
		"role":                    enum(ids(len(p.Roles), func(i int) string { return p.Roles[i].ID }), "the stakeholder's role on the deal"),
		"person_field":            enum(ids(len(p.PersonFields), func(i int) string { return p.PersonFields[i].ID }), "a person-profile field"),
		"stage":                   enum(ids(len(p.Stages), func(i int) string { return p.Stages[i].ID }), "the deal stage entered"),
		"task_status":             enum(TaskStatuses, "what happened to an open next step"),
		"change":                  enum(FactChanges, "what fact changed"),
		"value":                   str,
		"task":                    str,
		"name":                    str,
		"title":                   str,
		"alias":                   str,
		"corrects_stakeholder_id": str,
	}
	if len(grades) > 0 {
		fields["evidence_grade"] = enum(grades, "the grade of the evidence")
	}
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"mutations"},
		"properties": map[string]any{
			"mutations": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"intent", "evidence"},
					"properties": map[string]any{
						"intent":         enum(IntentNames(), "one of the fixed capture intents"),
						"deal_id":        str,
						"stakeholder_id": str,
						"fields": map[string]any{
							"type": "object", "additionalProperties": false, "properties": fields,
						},
						"evidence":    map[string]any{"type": "string", "description": "the words of the utterance that support this mutation, copied exactly"},
						"due_date":    map[string]any{"type": "string", "description": "YYYY-MM-DD, resolved against recorded_at"},
						"occurred_at": map[string]any{"type": "string", "description": "YYYY-MM-DD or RFC 3339, resolved against recorded_at"},
					},
				},
			},
			"question": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"text", "reason"},
				"properties": map[string]any{
					"text":    str,
					"reason":  enum(QuestionWhy, "why the rep must answer"),
					"options": map[string]any{"type": "array", "items": str},
				},
			},
		},
	}
	b, _ := json.Marshal(schema)
	return ToolDefinition{
		Name: ToolName,
		Description: fmt.Sprintf("Propose ledger mutations for the rep's utterance under pack %s. Each mutation names one intent, its targets by id and the words that support it. "+
			"If a person or deal is ambiguous, ask one question instead of guessing. Code applies the risk tiers; never include one.", p.Ref()),
		InputSchema: b,
	}
}

// sortedKeys returns a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidateArgs checks propose_mutations arguments against the pack's tool schema.
func ValidateArgs(p *Pack, args json.RawMessage) error {
	return toolschema.ValidateSchema(ToolDef(p).InputSchema, args)
}
