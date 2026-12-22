package tunemodule

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers"
	"t10-finetune/internal/uploads"
)

// A form for each kind of job. Each field is one of the kind's inputs (jobinputs.go); the form
// turns what a person entered into those inputs, and startJob checks them as it checks the
// API's. Choices come from the project: its uploads, records, run settings, dataset versions
// and runs.

// formKind is how a field is entered.
type formKind string

const (
	formInt     formKind = "int"
	formNumber  formKind = "number"
	formText    formKind = "text"
	formLong    formKind = "long"  // several lines of text
	formLines   formKind = "lines" // a list, one item per line
	formBool    formKind = "bool"
	formChoice  formKind = "choice"
	formChoices formKind = "choices" // several of a list
)

type formField struct {
	Key            string
	En, Zh         string
	HintEn, HintZh string
	Kind           formKind
	Rows           int // a long field's height in lines (default 3)
}

// jobForm is one kind's form.
type jobForm struct {
	Kind             string
	En, Zh           string // its title
	AboutEn, AboutZh string
	Paid             bool // it may cost money: it also takes fake and spend_limit
	Fields           []formField
}

var paidFields = []formField{
	{Key: "fake", En: "Dry run with the offline model (no cost, made-up output)", Zh: "使用离线模型试运行（不花费，输出为模拟内容）", Kind: formBool},
	{Key: "spend_limit", En: "Spend limit (USD)", Zh: "花费上限（美元）", HintEn: "Empty is the project's limit. It can only be lower.", HintZh: "留空即使用项目的上限，只能更低。", Kind: formNumber},
}

// jobForms are the forms, in the order the Jobs page offers them. A test checks that every job
// kind has one.
var jobForms = []jobForm{
	{Kind: "source.import", En: "Import an uploaded file", Zh: "导入上传的文件",
		AboutEn: "Choose a file. Its page shows how it will be read before anything is imported.", AboutZh: "选择一个文件。导入前，文件页面会显示读取结果。",
		Fields: []formField{{Key: "upload", En: "File", Zh: "文件", Kind: formChoice}}},
	{Kind: "source.generate.seeds", En: "Generate drafts from seed records", Zh: "根据种子记录生成草稿", Paid: true,
		AboutEn: "The generation model writes new examples like the seeds. They arrive as drafts for review.", AboutZh: "生成模型会参照种子写出新的样本，以草稿形式进入审核。",
		Fields: []formField{
			{Key: "seed_ids", En: "Seeds (approved records)", Zh: "种子（已通过的记录）", HintEn: "Hold Ctrl or ⌘ to choose several.", HintZh: "按住 Ctrl 或 ⌘ 可多选。", Kind: formChoices},
			{Key: "n", En: "Drafts to generate", Zh: "生成草稿数", Kind: formInt},
			{Key: "seeds_per_call", En: "Seeds shown in each prompt", Zh: "每次提示展示的种子数", Kind: formInt},
			{Key: "category", En: "Category of the drafts", Zh: "草稿类别", HintEn: "Empty keeps each seed's own.", HintZh: "留空则沿用种子的类别。", Kind: formText},
			{Key: "instructions", En: "Instructions for the model", Zh: "给模型的说明", Kind: formLong},
		}},
	{Kind: "source.generate.brief", En: "Generate drafts from a brief", Zh: "根据描述生成草稿", Paid: true,
		AboutEn: "Describe the assistant you want, and the generation model writes conversations it would have. Needs no file and no approved records, so it's a way to start a new project. They arrive as drafts for review.",
		AboutZh: "描述你想要的助手，生成模型会写出它可能进行的对话。不需要文件或已通过的记录，适合新项目起步。生成的对话以草稿形式进入审核。",
		Fields: []formField{
			{Key: "brief", En: "The assistant", Zh: "助手描述", Kind: formLong, Rows: 5,
				HintEn: "What it's for, who asks it, how it answers and what it must not do. For example: Answers customers of an online shop about their orders: where an order is, changing the address, late deliveries. Short, friendly replies; never promises refunds.",
				HintZh: "它的用途、提问的人、回答方式以及不能做的事。例如：为网店顾客解答订单问题——订单位置、修改地址、延迟送达。回答简短友好，从不承诺退款。"},
			{Key: "topics", En: "Topics to cover", Zh: "要覆盖的话题", Kind: formLines, Rows: 5,
				HintEn: "One per line. The drafts are spread across them in turn. Empty lets the model choose.", HintZh: "每行一个，草稿会依次分配到各话题。留空则由模型决定。"},
			{Key: "examples", En: "Example conversations (optional)", Zh: "示例对话（可选）", Kind: formLong, Rows: 8,
				HintEn: "Two or three conversations showing the tone and format you want, as User: and Assistant: turns, with a line of --- between conversations. They guide the model and don't become records.",
				HintZh: "两三段体现你想要的语气和格式的对话，用 User: 和 Assistant: 开头标出每轮，对话之间用一行 --- 分隔。它们只用来引导模型，不会成为记录。"},
			{Key: "n", En: "Drafts to generate", Zh: "生成草稿数", HintEn: "At most 500.", HintZh: "最多 500。", Kind: formInt},
			{Key: "category", En: "Category of the drafts", Zh: "草稿类别", Kind: formText},
			{Key: "instructions", En: "Instructions for the model", Zh: "给模型的说明", Kind: formLong},
		}},
	{Kind: "source.generate.docs", En: "Generate questions from documents", Zh: "根据文档生成问答", Paid: true,
		AboutEn: "Each passage of the documents gets questions and answers, as drafts for review.", AboutZh: "文档的每个段落都会生成问答，以草稿形式进入审核。",
		Fields: []formField{
			{Key: "uploads", En: "Documents (uploaded Markdown or text)", Zh: "文档（已上传的 Markdown 或文本）", Kind: formChoices},
			{Key: "per_passage", En: "Questions per passage", Zh: "每段问题数", Kind: formInt},
			{Key: "max_passages", En: "At most this many passages", Zh: "最多段落数", HintEn: "0 is all of them.", HintZh: "0 表示全部。", Kind: formInt},
			{Key: "chunk_chars", En: "Passage length (characters)", Zh: "段落长度（字符）", Kind: formInt},
			{Key: "category", En: "Category", Zh: "类别", Kind: formText},
			{Key: "instructions", En: "Instructions for the model", Zh: "给模型的说明", Kind: formLong},
		}},
	{Kind: "source.distill", En: "Answer waiting drafts", Zh: "回答待答草稿", Paid: true,
		AboutEn: "The teacher model writes the answer for drafts that have only a question.", AboutZh: "教师模型为只有问题的草稿写出回答。",
		Fields: []formField{{Key: "limit", En: "At most this many drafts", Zh: "最多草稿数", HintEn: "0 is all of them.", HintZh: "0 表示全部。", Kind: formInt}}},
	{Kind: "quality.run", En: "Check quality", Zh: "质量检查", Paid: true,
		AboutEn: "Removes duplicates, applies the rules and asks the judge model, then queues clean records for review.", AboutZh: "去重、应用规则并调用评审模型，然后把合格记录送去审核。",
		Fields: []formField{
			{Key: "no_judge", En: "Skip the judge model (free checks only)", Zh: "跳过评审模型（只做免费检查）", Kind: formBool},
			{Key: "rescore", En: "Score records the judge has already scored again", Zh: "重新评分已评过的记录", Kind: formBool},
		}},
	{Kind: "dataset.build", En: "Build a dataset version", Zh: "生成数据集版本",
		AboutEn: "Splits the approved records into training, validation and test sets.", AboutZh: "把已通过的记录分为训练集、验证集和测试集。",
		Fields: []formField{
			{Key: "train", En: "Training share", Zh: "训练集比例", Kind: formNumber},
			{Key: "val", En: "Validation share", Zh: "验证集比例", Kind: formNumber},
			{Key: "test", En: "Test share", Zh: "测试集比例", HintEn: "The three shares add up to 1.", HintZh: "三个比例之和为 1。", Kind: formNumber},
			{Key: "seed", En: "Split seed", Zh: "划分种子", HintEn: "The same records and seed give the same version.", HintZh: "相同的记录和种子会得到相同的版本。", Kind: formInt},
		}},
	{Kind: "run.submit", En: "Fine-tune", Zh: "微调", Paid: true,
		AboutEn: "Trains a model with run settings on a dataset version. The settings and version are fixed when you start.", AboutZh: "使用任务设置在数据集版本上训练模型。启动时即固定设置和版本。",
		Fields: []formField{
			{Key: "settings", En: "Run settings", Zh: "任务设置", Kind: formChoice},
			{Key: "dataset", En: "Dataset version", Zh: "数据集版本", Kind: formChoice},
			{Key: "from", En: "Or run an earlier run again", Zh: "或重新运行之前的任务", HintEn: "With its own settings and dataset version.", HintZh: "使用该任务原有的设置和数据集版本。", Kind: formChoice},
		}},
	{Kind: "run.refresh", En: "Check a run's status", Zh: "刷新任务状态",
		AboutEn: "Asks the provider how a run is doing. The worker also does this on its own.", AboutZh: "向服务商查询任务进度。工作进程也会自动查询。",
		Fields: []formField{{Key: "run_id", En: "Run", Zh: "任务", Kind: formChoice}}},
	{Kind: "run.cancel", En: "Cancel a run", Zh: "取消任务",
		AboutEn: "Asks the provider to stop an unfinished run.", AboutZh: "请服务商停止未完成的任务。",
		Fields: []formField{{Key: "run_id", En: "Run", Zh: "任务", Kind: formChoice}}},
	{Kind: "evaluation.run", En: "Evaluate a run", Zh: "评估任务", Paid: true,
		AboutEn: "Compares the tuned model with its base model on the test set, and applies the promotion gate.", AboutZh: "在测试集上比较微调模型与基座模型，并应用晋级条件。",
		Fields: []formField{{Key: "run_id", En: "Run", Zh: "任务", Kind: formChoice}}},
}

func formFor(kind string) (jobForm, bool) {
	for _, f := range jobForms {
		if f.Kind == kind {
			return f, true
		}
	}
	return jobForm{}, false
}

func (f jobForm) fields() []formField {
	if f.Paid {
		return slices.Concat(f.Fields, paidFields)
	}
	return f.Fields
}

// ---- What a form can offer ----

// runLine is one of a project's runs, as its index entry says.
type runLine struct{ ID, Status, Label string }

// formData is what the project has to choose from, read once per page.
type formData struct {
	// Categories are those the project's records use, suggested wherever a category is typed.
	Categories []string
	Uploads    []*uploads.Upload
	Approved   []*curation.Record
	Settings   []string
	Datasets   []*datasets.Version
	Runs       []runLine
	Approvals  int // approved records
	// Providers are the run settings' providers, by settings name; Missing what each
	// provider lacks, and Access the worker's model access record.
	Providers   map[string]string
	Missing     map[string][]string
	KnownReady  map[string]bool
	Access      llm.ProbeResult
	AccessKnown bool
}

// maxSeedChoices bounds how many approved records the seeds list offers.
const maxSeedChoices = 500

func (s *Server) formData(ctx context.Context, q *Req, sc jobScope) formData {
	var d formData
	d.Categories, _ = q.Store.Categories(ctx)
	d.Uploads, _ = sc.uploads().List()
	d.Approved, _ = q.Store.List(ctx, curation.Filter{States: []curation.State{curation.StateApproved}})
	d.Approvals = len(d.Approved)
	if len(d.Approved) > maxSeedChoices {
		d.Approved = d.Approved[len(d.Approved)-maxSeedChoices:] // the newest
	}
	all, _ := sc.allRunSettings()
	d.Providers, d.Missing, d.KnownReady = map[string]string{}, map[string][]string{}, map[string]bool{}
	for _, rs := range all {
		d.Settings = append(d.Settings, rs.Name)
		if _, top, err := parseYAML(rs.YAML); err == nil {
			p := scalar(child(top, "provider"))
			d.Providers[rs.Name] = p
			d.Missing[p], d.KnownReady[p] = sc.providerMissing(p)
		}
	}
	d.Access, d.AccessKnown = sc.modelAccess()
	d.Datasets, _ = datasets.List(filepath.Join(sc.Dir, artifacts.Datasets.Rel()))
	slices.SortFunc(d.Datasets, func(a, b *datasets.Version) int { return b.Manifest.CreatedAt.Compare(a.Manifest.CreatedAt) })
	es, _ := q.Store.Artifacts(ctx, curation.ArtifactRun)
	slices.SortFunc(es, func(a, b curation.ArtifactEntry) int { return b.CreatedAt.Compare(a.CreatedAt) })
	for _, e := range es {
		var sm map[string]any
		json.Unmarshal(e.Summary, &sm)
		st := strOf(sm["status"])
		d.Runs = append(d.Runs, runLine{e.Key, st, e.Key + " · " + strOf(sm["base_model"]) + " · " + st})
	}
	return d
}

func unfinished(status string) bool {
	return status == string(providers.StatusPending) || status == string(providers.StatusRunning)
}

func (d formData) runsWhere(keep func(runLine) bool) []runLine {
	var out []runLine
	for _, r := range d.Runs {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// unavailable says why a kind's form can't be used yet, or "" when it can.
func (d formData) unavailable(v module.View, kind string) string {
	switch kind {
	case "source.import":
		if len(d.Uploads) == 0 {
			return v.T("Upload a file first, on Uploads and imports.", "请先在“上传与导入”中上传文件。")
		}
	case "source.generate.docs":
		if !slices.ContainsFunc(d.Uploads, func(u *uploads.Upload) bool { return isDocument(u.Name) }) {
			return v.T("Upload a Markdown or text document first, on Uploads and imports.", "请先在“上传与导入”中上传 Markdown 或文本文档。")
		}
	case "source.generate.seeds":
		if d.Approvals == 0 {
			return v.T("Seeds are approved records, and this project has none yet. Reviewers approve records on Review.", "种子必须是已通过的记录，但该项目还没有。审核人在“审核”中通过记录。")
		}
	case "dataset.build":
		if d.Approvals == 0 {
			return v.T("A dataset is built from approved records, and this project has none yet. Reviewers approve records on Review.", "数据集由已通过的记录生成，但该项目还没有。审核人在“审核”中通过记录。")
		}
	case "run.submit":
		if len(d.Settings) == 0 {
			return v.T("This project has no run settings. Create them on Run settings.", "该项目没有任务设置。请在“任务设置”中创建。")
		}
		if len(d.Datasets) == 0 {
			return v.T("A run trains on a dataset version, and this project has none yet. Build one first.", "任务需要在数据集版本上训练，但该项目还没有。请先生成一个。")
		}
	case "run.refresh":
		if len(d.Runs) == 0 {
			return v.T("This project has no runs yet.", "该项目还没有任务。")
		}
	case "run.cancel":
		if len(d.runsWhere(func(r runLine) bool { return unfinished(r.Status) })) == 0 {
			return v.T("No run is unfinished.", "没有未完成的任务。")
		}
	case "evaluation.run":
		if len(d.runsWhere(func(r runLine) bool { return r.Status == string(providers.StatusSucceeded) })) == 0 {
			return v.T("A finished run is needed: evaluation compares its tuned model with the base model.", "需要一个已完成的任务：评估会比较其微调模型与基座模型。")
		}
	}
	return ""
}

// options are a choice field's choices.
func (d formData) options(v module.View, kind, key string) []option {
	none := option{"", v.T("(choose)", "（请选择）"), false}
	runs := func(keep func(runLine) bool) []option {
		out := []option{none}
		for _, r := range d.runsWhere(keep) {
			out = append(out, option{r.ID, r.Label, false})
		}
		return out
	}
	switch kind + "/" + key {
	case "source.import/upload":
		out := []option{none}
		for _, u := range d.Uploads {
			out = append(out, option{u.ID, u.Name, false})
		}
		return out
	case "source.generate.docs/uploads":
		var out []option
		for _, u := range d.Uploads {
			if isDocument(u.Name) {
				out = append(out, option{u.ID, u.Name, false})
			}
		}
		return out
	case "source.generate.seeds/seed_ids":
		var out []option
		for _, r := range d.Approved {
			out = append(out, option{r.ID, "[" + r.Category + "] " + firstUser(r), false})
		}
		return out
	case "run.submit/settings":
		return append([]option{none}, plain(d.Settings...)...)
	case "run.submit/dataset":
		out := []option{{"", v.T("What the settings say", "按任务设置"), false}, {"latest", v.T("The newest", "最新版本"), false}}
		for _, x := range d.Datasets {
			out = append(out, option{x.Manifest.Version, x.Manifest.Version + " · " + x.Manifest.CreatedAt.Format("2006-01-02 15:04"), false})
		}
		return out
	case "run.submit/from":
		return runs(func(runLine) bool { return true })
	case "run.refresh/run_id":
		return runs(func(runLine) bool { return true })
	case "run.cancel/run_id":
		return runs(func(r runLine) bool { return unfinished(r.Status) })
	case "evaluation.run/run_id":
		return runs(func(r runLine) bool { return r.Status == string(providers.StatusSucceeded) })
	}
	return nil
}

func firstUser(r *curation.Record) string {
	for _, m := range r.Messages {
		if m.Role == "user" {
			t := strings.Join(strings.Fields(m.Content), " ")
			if rs := []rune(t); len(rs) > 90 {
				t = string(rs[:90]) + "…"
			}
			return t
		}
	}
	return r.ID
}

// ---- From the form to the inputs ----

// formValue is a default input value as a form shows it.
func formValue(x any) string {
	switch n := x.(type) {
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(n, 'f', -1, 64)
	case bool:
		if n {
			return "on"
		}
		return ""
	case []any:
		parts := make([]string, len(n))
		for i, p := range n {
			parts[i] = strOf(p)
		}
		return strings.Join(parts, "\n")
	}
	return strOf(x)
}

// inputs are the job inputs a submitted form gives. A field left empty is left out, so the
// kind's default applies. Values that aren't numbers are problems, all reported together.
func (f jobForm) inputs(v module.View, vals url.Values) (map[string]any, map[string][]string) {
	in, problems := map[string]any{}, map[string][]string{}
	for _, fl := range f.fields() {
		t := strings.TrimSpace(vals.Get(fl.Key))
		switch fl.Kind {
		case formBool:
			if t != "" {
				in[fl.Key] = true
			}
		case formChoices:
			var picked []string
			for _, x := range vals[fl.Key] {
				if x = strings.TrimSpace(x); x != "" {
					picked = append(picked, x)
				}
			}
			if len(picked) > 0 {
				in[fl.Key] = picked
			}
		case formLines:
			var items []string
			for _, l := range strings.Split(vals.Get(fl.Key), "\n") {
				if l = strings.TrimSpace(l); l != "" {
					items = append(items, l)
				}
			}
			if len(items) > 0 {
				in[fl.Key] = items
			}
		case formInt:
			if t == "" {
				continue
			}
			n, err := strconv.ParseInt(t, 10, 64)
			if err != nil {
				problems[fl.Key] = append(problems[fl.Key], v.T("Give a whole number.", "请输入整数。"))
				continue
			}
			in[fl.Key] = n
		case formNumber:
			if t == "" {
				continue
			}
			n, err := strconv.ParseFloat(t, 64)
			if err != nil {
				problems[fl.Key] = append(problems[fl.Key], v.T("Give a number, such as 0.8.", "请输入数字，例如 0.8。"))
				continue
			}
			in[fl.Key] = n
		default:
			if t != "" {
				in[fl.Key] = vals.Get(fl.Key) // text is kept as it was typed
			}
		}
	}
	return in, problems
}

// problemOf is where a job's error belongs on its form: a field, or "" for the form as a whole.
func problemOf(err error) (field, text string) {
	text = strings.TrimPrefix(err.Error(), errInvalidInputs.Error()+": ")
	var fe *fieldError
	if errors.As(err, &fe) {
		return fe.field, text
	}
	return "", text
}

// ---- Pages ----

var jobFormBody = template.Must(template.New("jobForm").Parse(`{{define "suggest"}}{{if .Suggest}}<datalist id="suggest-{{.Key}}">{{range .Suggest}}<option value="{{.}}">{{end}}</datalist>{{end}}{{end}}{{.Links}}
<div class="card"><h2>{{.Title}}</h2><p class="mut">{{.About}}</p>
{{if .Unavailable}}<div class="notice warn">{{.Unavailable}}</div>{{end}}
{{.Readiness}}
{{if .Problems}}<div class="error">{{.V.T "Not started. Fix these and try again." "未启动。请修正以下问题后重试。"}}{{range .General}}<br>{{.}}{{end}}</div>{{end}}
{{if .Kind}}{{if eq .Kind "dataset.build"}}<p>{{.V.T "Approved records" "已通过的记录"}}: <b>{{.Approvals}}</b></p>
{{with .Guess}}<p class="mut">{{printf ($.V.T "At these shares, about %d training, %d validation and %d test examples." "按这些比例，约 %d 条训练、%d 条验证和 %d 条测试示例。") .Train .Val .Test}}</p>
{{if .Few}}<div class="notice warn">{{if .Enough}}{{printf ($.V.T "Few test examples: the tuned model is judged on the test split, and fewer than %d says little. At these shares, %d approved records give %d. You can still build it." "测试示例太少：微调模型在测试集上评估，少于 %d 条说明不了什么。按这些比例，%d 条已通过的记录才能得到 %d 条。你仍然可以生成。") .MinTest .Enough .MinTest}}{{else}}{{$.V.T "No test share: a version without test examples can't be evaluated. You can still build it and fine-tune on it." "测试比例为 0：没有测试示例的版本无法评估。你仍然可以生成并用它微调。"}}{{end}}</div>{{end}}{{end}}{{end}}{{end}}
<form method="post" action="{{.Base}}/start/{{.Kind}}">
<fieldset{{if .Unavailable}} disabled{{end}} style="border:0;padding:0;margin:0;display:flex;flex-direction:column;gap:.85rem;min-width:0">
{{range .Fields}}<div><label>{{if eq .Kind "bool"}}<input type="checkbox" name="{{.Key}}"{{if .Value}} checked{{end}}> {{.Label}}
{{else}}{{.Label}}
{{if eq .Kind "choice"}}<select name="{{.Key}}">{{range .Options}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select>
{{else if eq .Kind "choices"}}<select name="{{.Key}}" multiple size="8">{{range .Options}}<option value="{{.Value}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select>
{{else if or (eq .Kind "long") (eq .Kind "lines")}}<textarea name="{{.Key}}" rows="{{.Rows}}">{{.Value}}</textarea>
{{else}}<input name="{{.Key}}" value="{{.Value}}"{{if ne .Kind "text"}} inputmode="decimal"{{end}}{{if .Suggest}} list="suggest-{{.Key}}" autocomplete="off"{{end}}>{{template "suggest" .}}{{end}}{{end}}</label>
{{range .Problems}}<div class="error">{{.}}</div>{{end}}{{if .Hint}}<p class="mut">{{.Hint}}</p>{{end}}</div>{{end}}
{{if .Paid}}<p class="mut">{{.V.T "This job first works out what it will cost; you confirm the estimate before anything is spent." "此作业会先估算费用，你确认后才会开始花费。"}}</p>{{end}}
<div class="row"><button class="btn primary">{{if eq .Kind "source.import"}}{{.V.T "Next: check how it reads" "下一步：检查读取结果"}}{{else}}{{.V.T "Start" "启动"}}{{end}}</button>
<a class="button" href="{{.Base}}/jobs">{{.V.T "Back to jobs" "返回作业"}}</a></div></fieldset></form></div>`))

type formFieldView struct {
	Key, Label, Hint, Value string
	Kind                    formKind
	Rows                    int
	Options                 []option
	Problems                []string
	Suggest                 []string // values offered as the field is typed
}

// jobFormView is a kind's form filled with vals (or the kind's defaults where vals has none).
func (s *Server) jobFormView(v module.View, d formData, f jobForm, vals url.Values, problems map[string][]string, general []string) map[string]any {
	k := JobKinds[f.Kind]
	var fields []formFieldView
	for _, fl := range f.fields() {
		fv := formFieldView{Key: fl.Key, Label: v.T(fl.En, fl.Zh), Hint: v.T(fl.HintEn, fl.HintZh), Kind: fl.Kind, Rows: cmp.Or(fl.Rows, 3), Problems: problems[fl.Key]}
		given, ok := vals[fl.Key]
		var current []string
		switch {
		case ok:
			current = given
		case fl.Kind == formChoices:
			current = strings.Fields(formValue(k.defaults[fl.Key]))
		default:
			current = []string{formValue(k.defaults[fl.Key])}
		}
		if len(current) > 0 {
			fv.Value = current[0]
		}
		switch fl.Kind {
		case formChoice:
			opts := d.options(v, f.Kind, fl.Key)
			if f.Kind == "run.submit" && fl.Key == "settings" && !ok && len(d.Settings) > 0 && vals.Get("from") == "" {
				fv.Value = d.Settings[0]
			}
			fv.Options = choices(fv.Value, opts...)
		case formChoices:
			for _, o := range d.options(v, f.Kind, fl.Key) {
				o.Selected = slices.Contains(current, o.Value)
				fv.Options = append(fv.Options, o)
			}
		}
		if fl.Key == "category" {
			fv.Suggest = d.Categories
			if len(d.Categories) > 0 && fv.Hint == "" {
				fv.Hint = v.T("Choose one the project already uses to keep categories consistent, or type a new one.", "选择项目已有的类别以保持一致，或输入新类别。")
			}
		}
		fields = append(fields, fv)
	}
	out := map[string]any{"V": v, "Kind": f.Kind, "Title": v.T(f.En, f.Zh), "About": v.T(f.AboutEn, f.AboutZh), "Paid": f.Paid,
		"Fields": fields, "Problems": len(problems) > 0 || len(general) > 0, "General": general,
		"Unavailable": d.unavailable(v, f.Kind), "Approvals": d.Approvals}
	out["Readiness"] = modelNotice(v, f.Kind, d.Access, d.AccessKnown)
	if out["Readiness"] != template.HTML("") {
		// What works without model access comes first, beside the notice that says so.
		first := func(fv formFieldView) bool { return fv.Key == "fake" || fv.Key == "no_judge" }
		slices.SortStableFunc(fields, func(a, b formFieldView) int {
			switch {
			case first(a) && !first(b):
				return -1
			case first(b) && !first(a):
				return 1
			}
			return 0
		})
	}
	if f.Kind == "run.submit" {
		for _, fv := range fields {
			if p, ok := d.Providers[fv.Value]; fv.Key == "settings" && ok {
				out["Readiness"] = providerNotice(v, d.Missing[p], d.KnownReady[p])
			}
		}
	}
	if f.Kind == "dataset.build" && d.Approvals > 0 {
		share := map[string]float64{}
		for _, fv := range fields {
			share[fv.Key], _ = strconv.ParseFloat(strings.TrimSpace(fv.Value), 64)
		}
		out["Guess"] = guessSplits(d.Approvals, share["train"], share["val"], share["test"])
	}
	return out
}

func (s *Server) drawJobForm(w http.ResponseWriter, r *http.Request, q *Req, v module.View, data map[string]any, status int) {
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	data["Base"], data["Links"] = base, links(v, base)
	page := module.Page{Title: data["Title"].(string) + " · " + q.Project.Name, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	if err := jobFormBody.Execute(&b, data); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	s.Page(w, r, v, page)
}

// jobFormPage is GET …/start/{kind}: the kind's form, with any of its fields given in the
// query already chosen (such as ?dataset= from a dataset's row).
func (s *Server) jobFormPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	f, ok := formFor(r.PathValue("kind"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	vals := url.Values{}
	for _, fl := range f.fields() {
		if x, ok := r.URL.Query()[fl.Key]; ok {
			vals[fl.Key] = x
		}
	}
	s.drawJobForm(w, r, q, v, s.jobFormView(v, s.formData(r.Context(), q, sc), f, vals, nil, nil), http.StatusOK)
}

// jobFormStart is POST …/start/{kind}: start the job, or show the form again with what was
// entered and its problems.
func (s *Server) jobFormStart(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	f, ok := formFor(r.PathValue("kind"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		redirect(w, r, jobsBase(q.Caller.TenantID, q.Project.Name)+"/jobs", "error", err.Error())
		return
	}
	in, problems := f.inputs(v, r.PostForm)
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	var general []string
	if len(problems) == 0 {
		if f.Kind == "source.import" {
			// The file's page chooses its columns and previews it; the import starts there.
			id, _ := in["upload"].(string)
			if _, err := sc.upload(id); err != nil || id == "" {
				problems["upload"] = []string{v.T("Choose a file.", "请选择文件。")}
			} else {
				http.Redirect(w, r, base+"/uploads/"+url.PathEscape(id), http.StatusSeeOther)
				return
			}
		} else {
			b, _ := json.Marshal(in)
			j, err := s.startJob(r.Context(), q, f.Kind, b)
			if err == nil {
				redirect(w, r, base+"/jobs/"+j.ID, "notice", v.T("Started. A paid job shows its estimate here first.", "已启动。付费作业会先在这里显示估算。"))
				return
			}
			if field, text := problemOf(err); field != "" && slices.ContainsFunc(f.fields(), func(x formField) bool { return x.Key == field }) {
				problems[field] = append(problems[field], text)
			} else {
				general = append(general, text)
			}
		}
	}
	vals := url.Values{}
	for _, fl := range f.fields() {
		vals[fl.Key] = r.PostForm[fl.Key]
		if vals[fl.Key] == nil {
			vals[fl.Key] = []string{""}
		}
	}
	data := s.jobFormView(v, s.formData(r.Context(), q, sc), f, vals, problems, general)
	s.drawJobForm(w, r, q, v, data, http.StatusUnprocessableEntity)
}

// startLinks is the Jobs page's list of forms, each with why it can't be used yet.
func startLinks(v module.View, d formData) []map[string]string {
	var out []map[string]string
	for _, f := range jobForms {
		out = append(out, map[string]string{"Kind": f.Kind, "Title": v.T(f.En, f.Zh), "About": v.T(f.AboutEn, f.AboutZh), "Unavailable": d.unavailable(v, f.Kind)})
	}
	return out
}

// fineTuneLink is where a dataset version's "Fine-tune on it" goes.
func fineTuneLink(tenant, project, version string) string {
	return fmt.Sprintf("%s/start/run.submit?dataset=%s", jobsBase(tenant, project), url.QueryEscape(version))
}
