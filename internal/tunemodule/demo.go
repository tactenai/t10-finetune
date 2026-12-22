package tunemodule

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/uploads"
	"t10-finetune/templates"
)

// A project's demo data: the example conversations its template carries, imported as drafts
// through an ordinary upload and import, so its provenance names the demo file.

// demoData is a project template's demo conversations as one upload.
type demoData struct {
	Name          string // the upload's name, which records' provenance names
	Conversations int
	Data          []byte
}

// demoOf is the demo data of a template, or nil for a template without any.
func demoOf(template string) (*demoData, error) {
	files, err := templates.Demo(template)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	d := &demoData{Name: "demo-" + template + ".jsonl"}
	if len(files) == 1 {
		d.Name = "demo-" + files[0].Name
	}
	for _, f := range files {
		d.Data = append(d.Data, f.Data...)
		if len(d.Data) > 0 && d.Data[len(d.Data)-1] != '\n' {
			d.Data = append(d.Data, '\n')
		}
		d.Conversations += f.Conversations
	}
	return d, nil
}

// id is the upload ID the demo data has once saved: its content's SHA-256.
func (d *demoData) id() string {
	h := sha256.Sum256(d.Data)
	return hex.EncodeToString(h[:])
}

var demoCard = template.Must(template.New("demo").Parse(`<div class="card" id="demo"><h2>{{.V.T "Demo data" "演示数据"}}</h2>
<form method="post" action="{{.Base}}/uploads/demo">
<p>{{.V.T "This project's template comes with" "该项目的模板自带"}} <b>{{.D.Conversations}}</b> {{.V.T "example conversations. Load them to try checking, review, building a dataset and fine-tuning before you have data of your own. They arrive as drafts that reviewers see came from the demo data." "段示例对话。在拥有自己的数据之前，可以先加载它们来试用质量检查、审核、生成数据集和微调。它们以草稿形式进入，审核人可以看到它们来自演示数据。"}}</p>
{{with .Last}}<div class="notice warn">{{$.V.T "Already loaded on" "已于"}} {{.At.Format "2006-01-02 15:04"}}{{if .Done}}: {{.Added}} {{$.V.T "records added." "条记录已添加。"}}{{else}}{{$.V.T ", and it didn't finish." "加载，但未完成。"}}{{end}}</div>
<label><input type="checkbox" name="again" value="true" style="width:auto"> {{$.V.T "Load it again: its records are added a second time" "再次加载：其记录会被重复添加"}}</label>{{end}}
<button class="btn{{if not .Last}} primary{{end}}">{{.V.T "Load demo data" "加载演示数据"}}</button></form></div>`))

// demoOffer is the demo data card for a project's operators, or "" when its template has none.
func (s *Server) demoOffer(v module.View, q *Req, sc jobScope) template.HTML {
	if !q.Roles.Operate {
		return ""
	}
	d, err := demoOf(q.Project.Template)
	if err != nil || d == nil {
		return ""
	}
	var last *uploads.Import
	if u, err := sc.uploads().Get(d.id()); err == nil {
		last = u.LastImport()
	}
	var b bytes.Buffer
	if err := demoCard.Execute(&b, map[string]any{"V": v, "Base": jobsBase(q.Caller.TenantID, q.Project.Name), "D": d, "Last": last}); err != nil {
		return ""
	}
	return template.HTML(b.String())
}

// uploadsDemo saves the project's demo data as an upload and starts its import.
func (s *Server) uploadsDemo(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	d, err := demoOf(q.Project.Template)
	if err == nil && d == nil {
		err = errors.New(v.T("This project's template has no demo data.", "该项目的模板没有演示数据。"))
	}
	var u *uploads.Upload
	if err == nil {
		u, _, err = sc.uploads().Save(d.Name, q.Author.Name, bytes.NewReader(d.Data))
	}
	if err != nil {
		redirect(w, r, base+"/uploads", "error", err.Error())
		return
	}
	in, _ := json.Marshal(importInputs{Upload: u.ID, Format: "jsonl", CategoryField: "category", Again: r.FormValue("again") == "true"})
	j, err := s.startJob(r.Context(), q, "source.import", in)
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), errInvalidInputs.Error()+": ")
		if u.LastImport() != nil {
			msg = v.T("The demo data was already loaded. To add its records a second time, tick Load it again.", "演示数据已经加载过。若要再次添加其记录，请勾选“再次加载”。")
		}
		redirect(w, r, base+"/uploads", "error", msg)
		return
	}
	redirect(w, r, base+"/jobs/"+j.ID, "notice", v.T("Loading the demo data.", "正在加载演示数据。"))
}
