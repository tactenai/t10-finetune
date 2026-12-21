package tunemodule

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/eval"
	"t10-finetune/internal/runs"
	"t10-finetune/internal/uploads"
)

// Run settings are the run configs in a project's configs folder: configs/runs/<name>.yaml for
// those made in the app, and configs/<name>.yaml for those its template brought. The form edits
// the YAML in place, so comments and fields it doesn't show stay.

// runSettings is one of them.
type runSettings struct {
	Name string
	File string // relative to the project's folder, slash-separated
	YAML []byte
}

// hash names the content, so a save can tell whether it changed meanwhile.
func (r *runSettings) hash() string {
	sum := sha256.Sum256(r.YAML)
	return hex.EncodeToString(sum[:])
}

var settingsDirs = []string{"configs/runs", "configs"}

// problemsOf are a config error's problems, or the error itself.
func problemsOf(err error) []string {
	var ce *runs.ConfigError
	if errors.As(err, &ce) {
		return ce.Problems
	}
	return []string{err.Error()}
}

// runSettings reads the run settings called name.
func (sc jobScope) runSettings(name string) (*runSettings, error) {
	if !settingsName.MatchString(name) {
		return nil, notFound("run settings", name)
	}
	root, err := os.OpenRoot(sc.Dir)
	if err != nil {
		return nil, notFound("run settings", name)
	}
	defer root.Close()
	for _, d := range settingsDirs {
		file := d + "/" + name + ".yaml"
		if b, err := root.ReadFile(filepath.FromSlash(file)); err == nil && isRunConfig(b) {
			return &runSettings{Name: name, File: file, YAML: b}, nil
		}
	}
	return nil, notFound("run settings", name)
}

// isRunConfig tells a run config from a project's other YAML files, such as quality.yaml.
func isRunConfig(b []byte) bool {
	var m map[string]yaml.Node
	if yaml.Unmarshal(b, &m) != nil {
		return false
	}
	_, provider := m["provider"]
	_, model := m["base_model"]
	return provider && model
}

// allRunSettings are the project's run settings, by name.
func (sc jobScope) allRunSettings() ([]*runSettings, error) {
	names := map[string]bool{}
	for _, d := range settingsDirs {
		es, err := os.ReadDir(filepath.Join(sc.Dir, filepath.FromSlash(d)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range es {
			if name, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() {
				names[name] = true
			}
		}
	}
	var out []*runSettings
	for name := range names {
		if rs, err := sc.runSettings(name); err == nil {
			out = append(out, rs)
		}
	}
	slices.SortFunc(out, func(a, b *runSettings) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

var (
	errSettingsChanged = errors.New("someone else changed these run settings since you opened them; open them again to see their changes")
	errSettingsExist   = errors.New("the project already has run settings with this name")
	errSettingsName    = errors.New("the name must be lower-case letters, digits and hyphens, such as returns-v2")
)

// settingsMu keeps two saves apart. One service writes a project's settings: the volume is on
// one host.
var settingsMu sync.Mutex

// saveRunSettings writes run settings. hash is the content they were edited from, or "" for new
// ones.
func (sc jobScope) saveRunSettings(name, hash string, b []byte) error {
	if !settingsName.MatchString(name) || name == "new" { // new is the form for new ones
		return errSettingsName
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	file := settingsDirs[0] + "/" + name + ".yaml"
	now, err := sc.runSettings(name)
	switch {
	case err == nil && hash == "":
		return errSettingsExist
	case err == nil && now.hash() != hash, err != nil && hash != "":
		return errSettingsChanged
	case err == nil:
		file = now.File
	case sc.has("configs/" + name + ".yaml"): // such as quality, which isn't run settings
		return errSettingsExist
	}
	root, err := os.OpenRoot(sc.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.FromSlash(path.Dir(file)), 0o755); err != nil {
		return err
	}
	tmp := filepath.FromSlash(path.Dir(file) + "/." + name + ".tmp")
	if err := root.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return root.Rename(tmp, filepath.FromSlash(file))
}

func (sc jobScope) deleteRunSettings(name, hash string) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	now, err := sc.runSettings(name)
	if err != nil {
		return err
	}
	if now.hash() != hash {
		return errSettingsChanged
	}
	root, err := os.OpenRoot(sc.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(filepath.FromSlash(now.File))
}

// newRunSettings is what the form for new run settings starts from: the offline provider, so
// the first run costs nothing.
const newRunSettings = `name: ""
provider: fake
base_model: fake/llama-3.1-8b-instruct
method: lora
hyperparameters: {epochs: 3, learning_rate: 0.0002, lora_rank: 16, lora_alpha: 32}
dataset: latest
spend_cap_usd: 5
seed: 0

eval:
  metrics:
    - {name: exact, type: exact_match}
  sanity_set: ""
  sanity_metric: exact
  temperature: 0

gate:
  metric: exact
  min_improvement: 0.05
  max_sanity_drop: 0.05
`

// ---- The form ----

// settingKind is how a field is shown and read.
type settingKind string

const (
	textSetting   settingKind = "text"
	intSetting    settingKind = "int"
	numberSetting settingKind = "number"
	choiceSetting settingKind = "choice"
	filesSetting  settingKind = "files" // several project files
)

// settingField is one field of the run settings form. Its key is its path in the YAML, which is
// also how problems name it.
type settingField struct {
	Key            string
	En, Zh         string
	Kind           settingKind
	HintEn, HintZh string
	// Mode is the kind of evaluation it is for: chat, rollout or extraction; "" for every one.
	Mode string
}

type settingSection struct {
	En, Zh string
	Fields []settingField
}

var runSections = []settingSection{
	{"Model", "模型", []settingField{
		{Key: "name", En: "Name for the tuned model", Zh: "微调模型名称"},
		{Key: "provider", En: "Provider", Zh: "服务商", Kind: choiceSetting},
		{Key: "base_model", En: "Base model", Zh: "基座模型", HintEn: "The provider's ID for it. The provider says which it offers when the run's cost is worked out.", HintZh: "服务商的模型 ID。估算费用时会检查服务商是否提供。"},
		{Key: "method", En: "Method", Zh: "方法", Kind: choiceSetting},
	}},
	{"Data and cost", "数据与费用", []settingField{
		{Key: "dataset", En: "Dataset version", Zh: "数据集版本", Kind: choiceSetting, HintEn: "\"latest\" is the newest one when a run is started.", HintZh: "“latest”为启动任务时的最新版本。"},
		{Key: "spend_cap_usd", En: "Most a run may cost (USD)", Zh: "单次任务费用上限（美元）", Kind: numberSetting},
		{Key: "max_tokens", En: "Tokens per example at most", Zh: "每个样本最多 token 数", Kind: intSetting, HintEn: "Empty for the base model's limit.", HintZh: "留空则使用基座模型的上限。"},
		{Key: "seed", En: "Seed", Zh: "随机种子", Kind: intSetting},
	}},
	{"Training (empty for the provider's default)", "训练（留空则使用服务商默认值）", []settingField{
		{Key: "hyperparameters.epochs", En: "Epochs", Zh: "训练轮数", Kind: intSetting},
		{Key: "hyperparameters.learning_rate", En: "Learning rate", Zh: "学习率", Kind: numberSetting},
		{Key: "hyperparameters.batch_size", En: "Batch size", Zh: "批大小", Kind: intSetting},
		{Key: "hyperparameters.warmup_ratio", En: "Warm-up share", Zh: "预热比例", Kind: numberSetting},
		{Key: "hyperparameters.lora_rank", En: "LoRA rank", Zh: "LoRA 秩", Kind: intSetting},
		{Key: "hyperparameters.lora_alpha", En: "LoRA alpha", Zh: "LoRA alpha", Kind: intSetting},
		{Key: "hyperparameters.lora_dropout", En: "LoRA dropout", Zh: "LoRA dropout", Kind: numberSetting},
	}},
	{"Evaluation", "评估", []settingField{
		{Key: "eval.mode", En: "Compare the models by", Zh: "模型比较方式", Kind: choiceSetting},
		{Key: "eval.sanity_set", En: "General-ability questions", Zh: "通用能力题集", Kind: choiceSetting, HintEn: "A JSONL file in the project. It shows whether the tuned model forgot what the base model could do.", HintZh: "项目中的 JSONL 文件，用于检查微调后的模型是否遗忘原有能力。"},
		{Key: "eval.sanity_metric", En: "Measure for those", Zh: "通用能力指标", HintEn: "One of the measures below.", HintZh: "下方指标之一。"},
		{Key: "eval.limit", En: "Test examples at most", Zh: "最多测试样本数", Kind: intSetting, HintEn: "Empty for all.", HintZh: "留空为全部。"},
		{Key: "eval.temperature", En: "Temperature", Zh: "温度", Kind: numberSetting},
		{Key: "eval.max_tokens", En: "Tokens per answer at most", Zh: "每个回答最多 token 数", Kind: intSetting},
		{Key: "eval.rollout.tasks", En: "Held-out tasks", Zh: "留出任务集", Kind: choiceSetting, Mode: "rollout"},
		{Key: "eval.rollout.attempts", En: "Attempts per task", Zh: "每个任务尝试次数", Kind: intSetting, Mode: "rollout"},
		{Key: "eval.rollout.spend_limit_usd", En: "Spend limit (USD)", Zh: "花费上限（美元）", Kind: numberSetting, Mode: "rollout"},
		{Key: "eval.extraction.gold", En: "Gold sets", Zh: "黄金集", Kind: filesSetting, Mode: "extraction"},
		{Key: "eval.extraction.limit", En: "Items per gold set at most", Zh: "每个黄金集最多条数", Kind: intSetting, Mode: "extraction"},
		{Key: "eval.extraction.spend_limit_usd", En: "Spend limit (USD)", Zh: "花费上限（美元）", Kind: numberSetting, Mode: "extraction"},
	}},
	{"To be promoted, the tuned model must (0 to 1)", "晋级条件（0 到 1）", []settingField{
		{Key: "gate.metric", En: "be judged on this measure", Zh: "判定指标", HintEn: "One of the measures below.", HintZh: "下方指标之一。", Mode: "chat"},
		{Key: "gate.min_improvement", En: "beat the base model by", Zh: "至少超过基座模型", Kind: numberSetting, Mode: "chat"},
		{Key: "gate.max_sanity_drop", En: "lose at most, on general ability", Zh: "通用能力最多下降", Kind: numberSetting},
		{Key: "gate.min_success_improvement", En: "solve more tasks by", Zh: "任务成功率至少提高", Kind: numberSetting, Mode: "rollout"},
		{Key: "gate.max_invalid_call_increase", En: "make more invalid calls by at most", Zh: "无效调用率最多上升", Kind: numberSetting, Mode: "rollout"},
		{Key: "gate.min_f1_improvement", En: "beat the base model's F1 by", Zh: "F1 至少提高", Kind: numberSetting, Mode: "extraction"},
		{Key: "gate.max_guess_increase", En: "guess more often by at most", Zh: "猜测率最多上升", Kind: numberSetting, Mode: "extraction"},
		{Key: "gate.max_invalid_increase", En: "make more invalid calls by at most", Zh: "无效调用率最多上升", Kind: numberSetting, Mode: "extraction"},
		{Key: "gate.held_out_floor", En: "score at least, on held-out packs", Zh: "留出方案包最低得分", Kind: numberSetting, Mode: "extraction"},
		{Key: "gate.max_held_out_drop", En: "lose at most, on held-out packs", Zh: "留出方案包最多下降", Kind: numberSetting, Mode: "extraction"},
	}},
}

// metricParts are the parts of a measure the form shows. Others, such as a judge's rubric, are
// kept.
var metricParts = []string{"name", "type", "pattern"}

func metricKey(i int, part string) string { return fmt.Sprintf("eval.metrics[%d].%s", i, part) }

// ---- Reading and changing the YAML ----

func parseYAML(b []byte) (doc, top *yaml.Node, err error) {
	doc = &yaml.Node{}
	if err := yaml.Unmarshal(b, doc); err != nil {
		return nil, nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("these run settings aren't a list of fields")
	}
	return doc, doc.Content[0], nil
}

// child is the value of a mapping's key, or nil.
func child(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func lookup(top *yaml.Node, key string) *yaml.Node {
	n := top
	for _, k := range strings.Split(key, ".") {
		n = child(n, k)
	}
	return n
}

// scalar is a field's text as the YAML has it, or "".
func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return ""
	}
	return n.Value
}

func removeKey(m *yaml.Node, key string) {
	if m == nil || m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = slices.Delete(m.Content, i, i+2)
			return
		}
	}
}

func setKey(m *yaml.Node, key string, v *yaml.Node) {
	k := &yaml.Node{}
	k.SetString(key)
	m.Content = append(m.Content, k, v)
}

// ensure is the node at a key's path, made if it isn't there.
func ensure(top *yaml.Node, key string) *yaml.Node {
	n, parts := top, strings.Split(key, ".")
	for i, k := range parts {
		next := child(n, k)
		if next == nil || i < len(parts)-1 && next.Kind != yaml.MappingNode {
			removeKey(n, k)
			next = &yaml.Node{Kind: yaml.MappingNode}
			if i == len(parts)-1 {
				next = &yaml.Node{Kind: yaml.ScalarNode}
			}
			setKey(n, k, next)
		}
		n = next
	}
	return n
}

// setValue sets a scalar to what was entered, or returns why it can't be.
func setValue(n *yaml.Node, kind settingKind, v string) (problem string) {
	switch kind {
	case intSetting:
		if _, err := strconv.ParseInt(v, 10, 64); err != nil {
			return "must be a whole number"
		}
	case numberSetting:
		if f, err := strconv.ParseFloat(v, 64); err != nil || math.IsNaN(f) || math.IsInf(f, 0) || strings.ContainsAny(v, "xX_pP") {
			return "must be a number"
		}
	default:
		n.SetString(v)
		return ""
	}
	n.Kind, n.Tag, n.Style, n.Value = yaml.ScalarNode, "", 0, v
	return ""
}

func stringsOf(n *yaml.Node) []string {
	var out []string
	if n != nil && n.Kind == yaml.SequenceNode {
		for _, c := range n.Content {
			out = append(out, c.Value)
		}
	}
	return out
}

// editRunSettings is src with a form's values set. Fields the form didn't send, and those it
// doesn't have, stay as they are. It returns a problem, as "field: why", for each value that
// isn't of its field's kind.
func editRunSettings(src []byte, form url.Values) ([]byte, []string, error) {
	doc, top, err := parseYAML(src)
	if err != nil {
		return nil, nil, err
	}
	var problems []string
	for _, sec := range runSections {
		for _, f := range sec.Fields {
			if f.Kind == filesSetting {
				if !form.Has(f.Key + ".sent") { // a list with nothing chosen sends nothing itself
					continue
				}
				want := slices.DeleteFunc(slices.Clone(form[f.Key]), func(s string) bool { return s == "" })
				if slices.Equal(want, stringsOf(lookup(top, f.Key))) {
					continue
				}
				n := ensure(top, f.Key)
				*n = yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
				for _, v := range want {
					c := &yaml.Node{}
					c.SetString(v)
					n.Content = append(n.Content, c)
				}
				continue
			}
			v := strings.TrimSpace(form.Get(f.Key))
			if !form.Has(f.Key) || v == scalar(lookup(top, f.Key)) {
				continue
			}
			if v == "" {
				if i := strings.LastIndex(f.Key, "."); i < 0 {
					removeKey(top, f.Key)
				} else {
					removeKey(lookup(top, f.Key[:i]), f.Key[i+1:])
				}
				continue
			}
			if p := setValue(ensure(top, f.Key), f.Kind, v); p != "" {
				problems = append(problems, f.Key+": "+p)
			}
		}
	}
	editMetrics(top, form)
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, nil, err
	}
	return b.Bytes(), problems, enc.Close()
}

// maxMetrics bounds how many measures a form may send.
const maxMetrics = 50

func editMetrics(top *yaml.Node, form url.Values) {
	if !form.Has(metricKey(0, "name")) {
		return
	}
	list := lookup(top, "eval.metrics")
	if list == nil || list.Kind != yaml.SequenceNode {
		list = ensure(top, "eval.metrics")
		*list = yaml.Node{Kind: yaml.SequenceNode}
	}
	var kept []*yaml.Node
	for i := 0; i < maxMetrics && form.Has(metricKey(i, "name")); i++ {
		item := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
		if i < len(list.Content) && list.Content[i].Kind == yaml.MappingNode {
			item = list.Content[i]
		}
		empty := true
		for _, part := range metricParts {
			v := strings.TrimSpace(form.Get(metricKey(i, part)))
			empty = empty && v == ""
			switch {
			case v == scalar(child(item, part)):
			case v == "":
				removeKey(item, part)
			default:
				ensure(item, part).SetString(v)
			}
		}
		if !empty {
			kept = append(kept, item)
		}
	}
	list.Content = kept
}

// checkRunSettings validates run settings edited from src ("" for none): as a run config, and
// that each file they name which src didn't is in the project and can be used.
func (sc jobScope) checkRunSettings(b, src []byte) []string {
	cfg, err := runs.ParseConfigIn(b, sc.Dir)
	var problems []string
	if err != nil {
		problems = problemsOf(err)
	}
	if cfg == nil { // read the files it names anyway, so every problem shows at once
		cfg = &runs.Config{}
		if yaml.Unmarshal(b, cfg) != nil {
			return problems
		}
	}
	if cfg.Dataset != "" && !plainID.MatchString(cfg.Dataset) {
		problems = append(problems, "dataset: not a dataset version")
	}
	var old runs.Config
	yaml.Unmarshal(src, &old)
	before := old.Files()
	for field, files := range cfg.Files() {
		for _, f := range files {
			if slices.Contains(before[field], f) || !filepath.IsLocal(f) { // ParseConfigIn says the latter
				continue
			}
			if !sc.has(filepath.ToSlash(f)) {
				problems = append(problems, field+": "+f+" isn't in the project")
				continue
			}
			if uploaded := strings.HasPrefix(filepath.ToSlash(filepath.Clean(f)), string(artifacts.Sources)+"/"); uploaded && field != "eval.sanity_set" {
				problems = append(problems, field+": an uploaded file can't be used here")
				continue
			}
			if field == "eval.sanity_set" {
				if rs, err := eval.LoadJSONL(filepath.Join(sc.Dir, f)); err != nil || len(rs) == 0 || len(rs[0].Messages) == 0 {
					problems = append(problems, field+": "+f+" isn't a JSONL file of conversations ({\"messages\": [...]} on each line)")
				}
			}
		}
	}
	slices.Sort(problems)
	return slices.Compact(problems)
}

// problemsByField sorts problems ("field: why") to the form's fields; general are the others.
func problemsByField(problems []string, metrics int) (byField map[string][]string, general []string) {
	byField = map[string][]string{}
	known := map[string]bool{}
	for _, sec := range runSections {
		for _, f := range sec.Fields {
			known[f.Key] = true
		}
	}
	for i := range metrics {
		for _, part := range metricParts {
			known[metricKey(i, part)] = true
		}
	}
	for _, p := range problems {
		field, why, ok := strings.Cut(p, ": ")
		if field == "hyperparameters.lora_*" {
			field = "hyperparameters.lora_rank"
		}
		if ok && known[field] {
			if !slices.Contains(byField[field], why) {
				byField[field] = append(byField[field], why)
			}
		} else {
			general = append(general, p)
		}
	}
	return byField, general
}

// fileChoice is a project file offered in the form.
type fileChoice struct{ Path, Label string }

// projectFiles are the project's JSONL files a run config may name, without the app's own
// (dataset versions, exports, runs). Uploads are included when uploaded is true.
func (sc jobScope) projectFiles(uploaded bool) []fileChoice {
	var out []fileChoice
	if uploaded {
		us, _ := sc.uploads().List()
		for _, u := range us {
			if strings.EqualFold(path.Ext(u.Name), ".jsonl") {
				out = append(out, fileChoice{string(artifacts.Sources) + "/" + u.ID, u.Name + " (" + u.At.Format("2006-01-02") + ")"})
			}
		}
	}
	for _, top := range []string{"configs", "data/eval", "data/gold", "data/tasks", "data/examples"} {
		filepath.WalkDir(filepath.Join(sc.Dir, filepath.FromSlash(top)), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Type().IsRegular() && strings.EqualFold(filepath.Ext(p), ".jsonl") && len(out) < 500 {
				rel, _ := filepath.Rel(sc.Dir, p)
				rel = filepath.ToSlash(rel)
				out = append(out, fileChoice{rel, rel})
			}
			return nil
		})
	}
	return out
}

// usesUpload is the name of run settings that use an upload, or "".
func (sc jobScope) usesUpload(u *uploads.Upload) string {
	all, _ := sc.allRunSettings()
	for _, rs := range all {
		if bytes.Contains(rs.YAML, []byte(u.ID)) {
			return rs.Name
		}
	}
	return ""
}
