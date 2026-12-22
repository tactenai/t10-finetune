package tunemodule

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/datasets"
	"t10-finetune/internal/llm"
	"t10-finetune/internal/providers"
)

// Where a project stands on the path from data to a judged model, and the one step to take
// next. The overview page draws it; empty lists show its step.

// Stages, in order.
const (
	stageData     = "data"
	stageCheck    = "check"
	stageReview   = "review"
	stageDataset  = "dataset"
	stageTrain    = "train"
	stageEvaluate = "evaluate"
	stageDeploy   = "deploy"
)

var stageOrder = []string{stageData, stageCheck, stageReview, stageDataset, stageTrain, stageEvaluate, stageDeploy}

// projectState is what a project holds, read once.
type projectState struct {
	Counts     map[curation.State]int
	Records    int
	Unimported []string // IDs of uploads never imported
	Datasets   []*datasets.Version
	Settings   int
	Runs       []stageRun
	Verdicts   map[string]string // run ID → the gate's verdict
	Jobs       []*curation.Job   // the newest 100
	Waiting    []*curation.Job   // jobs waiting for the viewer to confirm their estimate
	LastCheck  *curation.Job     // the newest quality job that succeeded
	// Access is the worker's model access record.
	Access      llm.ProbeResult
	AccessKnown bool
	// Reasons are each evaluation's reasons, by run; Worst the latest finished run's worst
	// categories when it was rejected, of WorstN test answers, or WorstErr.
	Reasons  map[string][]string
	Worst    []categoryScore
	WorstN   int
	WorstErr error
	// Submits are the run.submit jobs' inputs, by the run they made.
	Submits map[string]submitInputs
}

type stageRun struct {
	ID, Status, Dataset string
	NoTest              bool // its dataset version has no test examples
	Fake                bool // submitted as a dry run
}

func (s *Server) readProjectState(ctx context.Context, q *Req, sc jobScope) projectState {
	st := projectState{Verdicts: map[string]string{}, Reasons: map[string][]string{}}
	st.Counts, _ = q.Store.StateCounts(ctx)
	for _, n := range st.Counts {
		st.Records += n
	}
	if us, err := sc.uploads().List(); err == nil {
		for _, u := range us {
			if len(u.Imports) == 0 {
				st.Unimported = append(st.Unimported, u.ID)
			}
		}
	}
	st.Datasets, _ = datasets.List(filepath.Join(sc.Dir, artifacts.Datasets.Rel()))
	slices.SortFunc(st.Datasets, func(a, b *datasets.Version) int { return b.Manifest.CreatedAt.Compare(a.Manifest.CreatedAt) })
	if all, err := sc.allRunSettings(); err == nil {
		st.Settings = len(all)
	}
	es, _ := q.Store.Artifacts(ctx, curation.ArtifactRun)
	slices.SortFunc(es, func(a, b curation.ArtifactEntry) int { return b.CreatedAt.Compare(a.CreatedAt) })
	for _, e := range es {
		var sm map[string]any
		json.Unmarshal(e.Summary, &sm)
		ds := strOf(sm["dataset_version"])
		st.Runs = append(st.Runs, stageRun{ID: e.Key, Status: strOf(sm["status"]), Dataset: ds, NoTest: testCount(sc.Dir, ds) == 0})
	}
	evs, _ := q.Store.Artifacts(ctx, curation.ArtifactEvaluation)
	for _, e := range evs {
		var sm map[string]any
		json.Unmarshal(e.Summary, &sm)
		st.Verdicts[e.Key] = strOf(sm["verdict"])
		st.Reasons[e.Key] = stringsIn(sm["reasons"])
	}
	st.Jobs, _ = q.Store.Jobs(ctx, 100)
	for _, j := range st.Jobs {
		if j.Kind == "quality.run" && j.State == curation.JobSucceeded && st.LastCheck == nil {
			st.LastCheck = j
		}
	}
	st.Waiting, _ = q.Store.AwaitingJobs(ctx, q.Author.Name, 20)
	st.Access, st.AccessKnown = sc.modelAccess()
	st.Submits = map[string]submitInputs{}
	for _, j := range st.Jobs {
		var res struct {
			RunID string `json:"run_id"`
		}
		if j.Kind != "run.submit" || json.Unmarshal(j.Result, &res) != nil || res.RunID == "" {
			continue
		}
		var in submitInputs
		json.Unmarshal(j.Inputs, &in)
		st.Submits[res.RunID] = in
	}
	for i, r := range st.Runs {
		st.Runs[i].Fake = st.Submits[r.ID].Fake
	}
	if done, _ := st.finishedRun(); done != nil && st.Verdicts[done.ID] == "reject" {
		st.Worst, st.WorstN, st.WorstErr = worstCategories(ctx, q.Store, sc.Dir, done.ID)
	}
	return st
}

// unfinished are the jobs queued, running or waiting for confirmation.
func (st projectState) unfinished() []*curation.Job {
	var out []*curation.Job
	for _, j := range st.Jobs {
		if !j.State.Done() {
			out = append(out, j)
		}
	}
	return out
}

// pending is an unfinished job of kind (for evaluation.run, of that run).
func (st projectState) pending(kind, run string) *curation.Job {
	for _, j := range st.unfinished() {
		if j.Kind != kind {
			continue
		}
		if run != "" {
			var in struct {
				RunID string `json:"run_id"`
			}
			json.Unmarshal(j.Inputs, &in)
			if in.RunID != run {
				continue
			}
		}
		return j
	}
	return nil
}

// finishedRun is the newest run that succeeded, and training the newest still going.
func (st projectState) finishedRun() (done, training *stageRun) {
	for i, r := range st.Runs {
		if r.Status == string(providers.StatusSucceeded) && done == nil {
			done = &st.Runs[i]
		}
		if unfinished(r.Status) && training == nil {
			training = &st.Runs[i]
		}
	}
	return done, training
}

// step is the next thing to do in a project. Href and Label are set when the viewer can do
// it; otherwise Who says who can.
type step struct {
	Stage, Text, Href, Label, Who string
	// Also are other things the viewer can do instead, after the main button.
	Also []link
}

// link is a secondary link of a step.
type link struct{ Href, Label string }

// also adds a link to s when allowed, the viewer's role permitting it.
func (s step) also(allowed bool, href, label string) step {
	if allowed && href != "" {
		s.Also = append(s.Also, link{href, label})
	}
	return s
}

func jobTitle(v module.View, kind string) string {
	if f, ok := formFor(kind); ok {
		return v.T(f.En, f.Zh)
	}
	return kind
}

// next works out the next step for the viewer of q.
func (st projectState) next(v module.View, q *Req) step {
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	operate := func(s step, href, label string) step {
		if q.Roles.Operate {
			s.Href, s.Label = href, label
		} else {
			s.Who = v.T("An operator of this project does this.", "由该项目的操作员完成。")
		}
		return s
	}
	running := func(stage string, j *curation.Job) step {
		return step{Stage: stage, Text: fmt.Sprintf(v.T("%s is %s.", "%s：%s。"), jobTitle(v, j.Kind), jobStateLabel(v, j.State)),
			Href: base + "/jobs/" + j.ID, Label: v.T("Open the job", "打开作业")}
	}
	// A job waiting for the viewer's confirmation comes first.
	if len(st.Waiting) > 0 {
		j := st.Waiting[0]
		return step{Stage: stageOf(j.Kind), Text: fmt.Sprintf(v.T("%s waits for you to confirm its estimate.", "%s 正在等待你确认费用估算。"), jobTitle(v, j.Kind)),
			Href: base + "/jobs/" + j.ID, Label: v.T("Confirm the estimate", "确认估算")}
	}
	drafts, waiting, approved := st.Counts[curation.StateDraft], st.Counts[curation.StateNeedsReview], st.Counts[curation.StateApproved]
	checking := st.pending("quality.run", "")
	switch {
	case drafts > 0 && checking != nil && st.Records > 0:
		// New drafts are being checked: they reach review next, whatever else the project has.
		return running(stageCheck, checking)
	case st.Records == 0:
		if j := st.pending("source.import", ""); j != nil {
			return running(stageData, j)
		}
		if len(st.Unimported) > 0 {
			return operate(step{Stage: stageData, Text: v.T("A file is uploaded and not imported yet.", "有已上传但尚未导入的文件。")},
				base+"/uploads/"+st.Unimported[0], v.T("Import it", "导入"))
		}
		return operate(step{Stage: stageData, Text: v.T("No data yet. Upload or paste examples, generate drafts from a brief, or load demo data.", "还没有数据。可以上传或粘贴示例、根据描述生成草稿，或加载演示数据。")},
			base+"/uploads", v.T("Bring data in", "导入数据"))
	case waiting > 0:
		s := step{Stage: stageReview, Text: fmt.Sprintf(v.T("%d records wait for review.", "%d 条记录等待审核。"), waiting)}
		if q.Roles.Review {
			s.Href, s.Label = base+"/review/queue", v.T("Review", "审核")
		} else {
			s.Who = v.T("A reviewer of this project does this.", "由该项目的审核人完成。")
		}
		return s
	case approved == 0 && drafts > 0:
		if j := st.pending("quality.run", ""); j != nil {
			return running(stageCheck, j)
		}
		if st.LastCheck == nil || st.LastCheck.FinishedAt.Before(st.newestDraftJob()) {
			return operate(step{Stage: stageCheck, Text: fmt.Sprintf(v.T("%d drafts haven't been checked.", "%d 条草稿尚未检查。"), drafts)},
				base+"/start/quality.run?no_judge=on", v.T("Check quality", "质量检查"))
		}
		return step{Stage: stageCheck, Text: fmt.Sprintf(v.T("The checks held back all %d drafts. Open them on Review to see why, edit them or let them through.", "检查拦下了全部 %d 条草稿。可在“审核”中查看原因、编辑或放行。"), drafts),
			Href: base + "/review/queue?state=draft", Label: v.T("See the drafts", "查看草稿")}
	case approved == 0:
		return step{Stage: stageReview, Text: v.T("No approved records yet. Reviewers approve records on Review; a dataset is built from them.", "还没有已通过的记录。审核人在“审核”中通过记录，数据集由这些记录生成。"),
			Href: base + "/review/queue", Label: v.T("Review", "审核")}
	case len(st.Datasets) == 0:
		if j := st.pending("dataset.build", ""); j != nil {
			return running(stageDataset, j)
		}
		if g := defaultGuess(approved); g.Few {
			s := operate(step{Stage: stageDataset, Text: fmt.Sprintf(v.T("%d approved records would give about %d test examples, too few to judge a tuned model on. At the default shares, %d approved records give %d. Add data first: generate drafts from a brief, paste or import examples.",
				"%d 条已通过的记录约能得到 %d 条测试示例，不足以评估微调模型。按默认比例，%d 条已通过的记录才能得到 %d 条。请先补充数据：根据描述生成草稿、粘贴或导入示例。"), approved, g.Test, g.Enough, g.MinTest)},
				base+"/uploads", v.T("Add data", "补充数据"))
			return s.also(q.Roles.Operate, base+"/start/dataset.build", v.T("Build anyway", "仍然生成"))
		}
		return operate(step{Stage: stageDataset, Text: fmt.Sprintf(v.T("%d approved records, and no dataset version yet.", "%d 条已通过的记录，还没有数据集版本。"), approved)},
			base+"/start/dataset.build", v.T("Build a dataset version", "生成数据集版本"))
	case st.Settings == 0:
		return operate(step{Stage: stageTrain, Text: v.T("No run settings yet: they say which model to fine-tune and how.", "还没有任务设置：它决定微调哪个模型以及如何微调。")},
			base+"/run-settings/new", v.T("New run settings", "新建任务设置"))
	}
	done, training := st.finishedRun()
	switch {
	case training != nil && (done == nil || st.newer(training.ID, done.ID)):
		return step{Stage: stageTrain, Text: fmt.Sprintf(v.T("A run is training (%s). Its model appears when it finishes.", "有任务正在训练（%s），完成后会出现模型。"), training.Status),
			Href: base + "/runs/" + url.PathEscape(training.ID), Label: v.T("Open the run", "打开任务")}
	case done == nil:
		if j := st.pending("run.submit", ""); j != nil {
			return running(stageTrain, j)
		}
		ver := st.Datasets[0].Manifest.Version
		return operate(step{Stage: stageTrain, Text: fmt.Sprintf(v.T("Dataset version %s is ready to fine-tune on.", "数据集版本 %s 可以用来微调。"), shortVersion(ver))},
			fineTuneLink(q.Caller.TenantID, q.Project.Name, ver), v.T("Fine-tune on it", "用它微调"))
	}
	if newest := st.Datasets[0].Manifest; newest.Version != done.Dataset && done.Dataset != "" {
		if j := st.pending("run.submit", ""); j != nil {
			return running(stageTrain, j)
		}
		text := fmt.Sprintf(v.T("Dataset version %s is newer than %s, which run %s trained on. Fine-tune on it to see whether the new data helps.", "数据集版本 %[1]s 比任务 %[3]s 所用的 %[2]s 更新。用它微调，看看新数据是否有帮助。"), shortVersion(newest.Version), shortVersion(done.Dataset), done.ID)
		if newest.Counts[datasets.Test] == 0 {
			text += " " + v.T("It has no test examples, so the new run can't be evaluated.", "它没有测试示例，因此新任务无法评估。")
		}
		return operate(step{Stage: stageTrain, Text: text}, st.trainAgainLink(q, done.ID, newest.Version), v.T("Fine-tune on it", "用它微调"))
	}
	if extra := approved - inVersion(st.Datasets[0].Manifest); extra > 0 {
		if j := st.pending("dataset.build", ""); j != nil {
			return running(stageDataset, j)
		}
		return operate(step{Stage: stageDataset, Text: fmt.Sprintf(v.T("%d approved records aren't in a dataset version yet. Build a new version to train on them.", "有 %d 条已通过的记录还不在任何数据集版本中。生成新版本，以便用它们训练。"), extra)},
			base+"/start/dataset.build", v.T("Build a new version", "生成新版本"))
	}
	if verdict, ok := st.Verdicts[done.ID]; ok {
		return st.afterVerdict(v, q, done.ID, verdict)
	}
	if done.NoTest {
		return operate(step{Stage: stageDataset, Text: fmt.Sprintf(v.T("Run %s finished, but its dataset version has no test examples to evaluate on. Approve more records and build a new version.", "任务 %s 已完成，但它的数据集版本没有测试示例可用于评估。请通过更多记录并生成新版本。"), done.ID)},
			base+"/start/dataset.build", v.T("Build a dataset version", "生成数据集版本"))
	}
	if j := st.pending("evaluation.run", done.ID); j != nil {
		if j.State == curation.JobAwaiting {
			return step{Stage: stageEvaluate, Text: fmt.Sprintf(v.T("The evaluation of run %s waits for %s to confirm its estimate.", "任务 %s 的评估正在等待 %s 确认费用估算。"), done.ID, j.StartedBy),
				Href: base + "/jobs/" + j.ID, Label: v.T("Open the job", "打开作业")}
		}
		return running(stageEvaluate, j)
	}
	if why := accessWhy(v, st.Access, st.AccessKnown); why != "" && !done.Fake {
		return step{Stage: stageEvaluate, Text: fmt.Sprintf(v.T("Run %s finished. Evaluating it needs model access, which isn't available: %s.", "任务 %s 已完成。评估需要模型访问，但目前不可用：%s。"), done.ID, why),
			Who: v.T("Whoever runs this deployment sets it. Once model access works, this offers evaluating the run.", "请由部署管理员设置。模型访问可用后，这里会提供评估。")}
	}
	return operate(step{Stage: stageEvaluate, Text: fmt.Sprintf(v.T("Run %s finished and hasn't been evaluated.", "任务 %s 已完成，尚未评估。"), done.ID)},
		base+"/start/evaluation.run?run_id="+url.QueryEscape(done.ID), v.T("Evaluate", "评估"))
}

// newestDraftJob is when the newest job that adds drafts finished, so checks older than it
// haven't seen every draft.
func (st projectState) newestDraftJob() (at time.Time) {
	for _, j := range st.Jobs {
		if addsDrafts(j.Kind) && j.State == curation.JobSucceeded && j.FinishedAt.After(at) {
			at = j.FinishedAt
		}
	}
	return at
}

// addsDrafts reports whether a job kind adds draft records.
func addsDrafts(kind string) bool {
	switch kind {
	case "source.import", "source.generate.seeds", "source.generate.docs", "source.generate.brief":
		return true
	}
	return false
}

// stageOf is the stage a job kind belongs to.
func stageOf(kind string) string {
	switch {
	case addsDrafts(kind):
		return stageData
	case kind == "quality.run":
		return stageCheck
	case kind == "dataset.build":
		return stageDataset
	case kind == "evaluation.run":
		return stageEvaluate
	}
	return stageTrain
}

// stageIndex is a stage's place in stageOrder.
func stageIndex(stage string) int { return slices.Index(stageOrder, stage) }

func jobStateLabel(v module.View, s curation.JobState) string {
	switch s {
	case curation.JobQueued:
		return v.T("queued", "排队中")
	case curation.JobRunning:
		return v.T("running", "运行中")
	case curation.JobAwaiting:
		return v.T("waiting for its estimate to be confirmed", "等待确认费用估算")
	}
	return string(s)
}

// minTest is how many test examples an evaluation needs to say much.
const minTest = 5

// splitGuess is what a dataset build should give, from n approved records and its shares.
type splitGuess struct {
	Train, Val, Test int
	Few              bool // fewer than minTest test examples expected
	Enough           int  // approved records that would give minTest at these shares; 0 with no test share
	MinTest          int
}

func guessSplits(n int, train, val, test float64) splitGuess {
	r := func(share float64) int { return int(math.Round(float64(n) * share)) }
	g := splitGuess{Train: r(train), Val: r(val), Test: r(test), MinTest: minTest}
	if float64(n)*test < minTest {
		g.Few = true
		if test > 0 {
			g.Enough = int(math.Ceil(minTest/test - 1e-9))
		}
	}
	return g
}

// defaultGuess is what a build with the form's default shares should give from n records.
func defaultGuess(n int) splitGuess {
	d := JobKinds["dataset.build"].defaults
	f := func(k string) float64 { x, _ := d[k].(float64); return x }
	return guessSplits(n, f("train"), f("val"), f("test"))
}

// afterVerdict is the next step once the latest finished run is evaluated.
func (st projectState) afterVerdict(v module.View, q *Req, run, verdict string) step {
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	evaluation := base + "/evaluations/" + url.PathEscape(run)
	if verdict == "promote" {
		s := step{Stage: stageEvaluate, Text: fmt.Sprintf(v.T("Run %s passed the gate. Deploying it isn't available yet. To improve it further, add data and train again.", "任务 %s 已通过晋级条件。暂不支持部署。如需进一步改进，可补充数据后再次训练。"), run),
			Href: evaluation, Label: v.T("See the evaluation", "查看评估")}
		return s.also(q.Roles.Operate, base+"/uploads", v.T("Add data", "补充数据")).also(true, base+"/compare", v.T("Runs compared", "任务对比"))
	}
	if verdict != "reject" {
		return step{Stage: stageEvaluate, Text: fmt.Sprintf(v.T("Run %s was evaluated: %s.", "任务 %s 已评估：%s。"), run, verdictLabel(v, verdict)), Href: evaluation, Label: v.T("See the evaluation", "查看评估")}
	}
	if st.WorstErr != nil || len(st.Worst) == 0 {
		text := fmt.Sprintf(v.T("Run %s was rejected.", "任务 %s 未通过。"), run)
		for _, r := range st.Reasons[run] {
			text += " " + r
		}
		return step{Stage: stageEvaluate, Text: text, Href: evaluation, Label: v.T("See the evaluation", "查看评估")}
	}
	name := func(c string) string {
		if c == "" {
			return v.T("no category", "无类别")
		}
		return c
	}
	var parts []string
	for _, c := range st.Worst {
		parts = append(parts, fmt.Sprintf(v.T("%s %+.2f (%d answers)", "%s %+.2f（%d 条回答）"), name(c.Category), c.Mean, c.N))
	}
	text := fmt.Sprintf(v.T("Run %s was rejected. Against the base model, the tuned model did worst on: %s. Adding or fixing records there, then building a new version and training again, is the next try.",
		"任务 %s 未通过。与基座模型相比，微调模型表现最差的类别：%s。可以在这些类别中补充或修正记录，然后生成新版本并再次训练。"), run, strings.Join(parts, v.T("; ", "；")))
	if st.WorstN < smallSample {
		text += " " + fmt.Sprintf(v.T("Only %d test answers were compared, so small differences may be chance.", "仅比较了 %d 条测试回答，较小的差异可能只是偶然。"), st.WorstN)
	}
	weak := st.Worst[0].Category
	generate := base + "/start/source.generate.brief"
	review := base + "/review/queue?state=approved"
	generateLabel, reviewLabel := v.T("Generate more records", "生成更多记录"), v.T("Review approved records", "审核已通过的记录")
	if weak != "" {
		generate += "?category=" + url.QueryEscape(weak)
		review += "&category=" + url.QueryEscape(weak)
		generateLabel = fmt.Sprintf(v.T("Generate more in %s", "在 %s 中生成更多"), weak)
		reviewLabel = fmt.Sprintf(v.T("Review approved %s records", "审核已通过的 %s 记录"), weak)
	}
	worst := evaluation + "/examples"
	s := step{Stage: stageEvaluate, Text: text}
	switch {
	case q.Roles.Operate:
		s.Href, s.Label = generate, generateLabel
		s = s.also(q.Roles.Review, review, reviewLabel)
	case q.Roles.Review:
		s.Href, s.Label = review, reviewLabel
		s.Who = v.T("An operator of this project adds records.", "由该项目的操作员补充记录。")
	default:
		s.Who = v.T("An operator of this project adds records.", "由该项目的操作员补充记录。")
	}
	return s.also(true, worst, v.T("Read the worst answers", "查看最差的回答")).also(true, base+"/compare", v.T("Runs compared", "任务对比"))
}

// newer reports whether run a was submitted after run b (Runs are newest first).
func (st projectState) newer(a, b string) bool {
	for _, r := range st.Runs {
		switch r.ID {
		case a:
			return true
		case b:
			return false
		}
	}
	return false
}

// trainAgainLink opens the Fine-tune form on version with the settings run was submitted with,
// when known.
func (st projectState) trainAgainLink(q *Req, run, version string) string {
	in := st.Submits[run]
	settings := in.Settings
	if settings == "" && in.From != "" {
		settings = st.Submits[in.From].Settings
	}
	link := fineTuneLink(q.Caller.TenantID, q.Project.Name, version)
	if settings != "" {
		link += "&settings=" + url.QueryEscape(settings)
	}
	return link
}

// inVersion is how many approved records a dataset version took account of: those it holds
// and those it left out on purpose.
func inVersion(m datasets.Manifest) int {
	n := len(m.Revisions)
	for _, k := range m.Excluded {
		n += k
	}
	return n
}
