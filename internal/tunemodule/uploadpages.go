package tunemodule

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/xiant10/t10-modkit/httpjson"
	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/sourcing"
	"t10-finetune/internal/uploads"
)

// previewRows is how many rows a preview shows.
const previewRows = 20

// receiveUpload stores the request's "file" part. It reads the body as a stream, so a file is
// never held in memory, and reads past a file that is too large, up to twice the limit, so the
// browser gets the answer instead of a dropped connection.
func receiveUpload(w http.ResponseWriter, r *http.Request, sc jobScope, by string) (*uploads.Upload, bool, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 2*uploads.MaxSize)
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, false, fmt.Errorf("%w: send a form with a file", errBadRequest)
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return nil, false, fmt.Errorf("%w: choose a file", errBadRequest)
		}
		if err != nil {
			return nil, false, fmt.Errorf("%w: %v", errBadRequest, err)
		}
		if part.FormName() != "file" {
			continue
		}
		if part.FileName() == "" {
			return nil, false, fmt.Errorf("%w: choose a file", errBadRequest)
		}
		u, existed, err := sc.uploads().Save(part.FileName(), by, part)
		if err != nil {
			io.Copy(io.Discard, r.Body)
			var over *http.MaxBytesError
			if errors.As(err, &over) {
				err = uploads.ErrTooLarge
			}
		}
		return u, existed, err
	}
}

func uploadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, uploads.ErrTooLarge):
		httpjson.Error(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, uploads.ErrNotText), errors.Is(err, uploads.ErrEmpty):
		httpjson.Error(w, http.StatusBadRequest, "invalid_params", err.Error())
	case errors.Is(err, uploads.ErrNotFound):
		httpjson.Error(w, http.StatusNotFound, "not_found", err.Error())
	default:
		jobError(w, err)
	}
}

// deleteUpload removes an upload, unless run settings use it.
func (sc jobScope) deleteUpload(id string) error {
	u, err := sc.upload(id)
	if err != nil {
		return err
	}
	if name := sc.usesUpload(u); name != "" {
		return fmt.Errorf("%w: the run settings %s use this file", errInvalidInputs, name)
	}
	return sc.uploads().Delete(id)
}

// ---- API ----

func (s *Server) apiUpload(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedOperate)
	if !ok {
		return
	}
	sc, err := s.jobScope(q)
	if err != nil {
		uploadError(w, err)
		return
	}
	var u *uploads.Upload
	var existed bool
	if isPaste(r) {
		if u, existed, err = receivePaste(w, r, sc, q.Author.Name); err != nil {
			pasteError(w, err)
			return
		}
	} else if u, existed, err = receiveUpload(w, r, sc, q.Author.Name); err != nil {
		uploadError(w, err)
		return
	}
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	module.Reply(w, status, u)
}

func (s *Server) apiUploads(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedSee)
	if !ok {
		return
	}
	sc, err := s.jobScope(q)
	if err != nil {
		uploadError(w, err)
		return
	}
	us, err := sc.uploads().List()
	if err != nil {
		uploadError(w, err)
		return
	}
	if us == nil {
		us = []*uploads.Upload{}
	}
	module.Reply(w, 200, map[string]any{"uploads": us})
}

func (s *Server) apiDeleteUpload(w http.ResponseWriter, r *http.Request) {
	q, ok := s.project(w, r, NeedOperate)
	if !ok {
		return
	}
	sc, err := s.jobScope(q)
	if err == nil {
		err = sc.deleteUpload(r.PathValue("upload"))
	}
	if err != nil {
		uploadError(w, err)
		return
	}
	module.Reply(w, 200, map[string]any{"deleted": r.PathValue("upload")})
}

// ---- Pages ----

var uploadFuncs = template.FuncMap{
	"size": func(n int64) string {
		switch {
		case n >= 1<<20:
			return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
		case n >= 1<<10:
			return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
		}
		return fmt.Sprintf("%d B", n)
	},
	"short": func(s string) string {
		if r := []rune(s); len(r) > 400 {
			return string(r[:400]) + "…"
		}
		return s
	},
}

var uploadsBody = template.Must(template.New("uploads").Funcs(uploadFuncs).Parse(`
{{.Links}}
{{.Demo}}
{{if .Operator}}<div class="card"><h2>{{.V.T "Upload a file" "上传文件"}}</h2>
<form method="post" action="{{.Base}}/uploads" enctype="multipart/form-data">
<label>{{.V.T "File" "文件"}} <input type="file" name="file" required accept=".csv,.jsonl,.ndjson,.txt,.md,.markdown,.json"></label>
<p class="mut">{{.V.T "Example conversations (CSV, JSONL or a plain-text transcript), agent sessions and their tool definitions, or documents (Markdown or text). Up to 64 MB, as UTF-8 text. You see how it will be read before anything is added." "示例对话（CSV、JSONL 或纯文本对话记录）、智能体会话及其工具定义，或文档（Markdown 或文本）。最大 64 MB，须为 UTF-8 文本。在添加任何内容之前，你会先看到读取结果。"}}</p>
<button class="btn primary">{{.V.T "Upload" "上传"}}</button></form></div>
<div class="card"><h2>{{.V.T "Or paste text" "或粘贴文本"}}</h2>
<form method="post" action="{{.Base}}/uploads/paste">
<label>{{.V.T "What it is" "内容类型"}} <select name="kind">{{range .PasteKinds}}<option value="{{.Value}}">{{.Label}}</option>{{end}}</select></label>
<label>{{.V.T "Text" "文本"}} <textarea name="text" rows="10" required placeholder="User: Where is my order?
Assistant: Let me check. It left our warehouse yesterday.
---
User: Can I change the delivery address?
Assistant: Yes, until the order ships."></textarea></label>
<label>{{.V.T "Name (optional)" "名称（可选）"}} <input name="name" maxlength="80"></label>
<p class="mut">{{.V.T "For text you have in an email or on a web page. Up to 1 MiB; it is kept like an uploaded file, and you see how it will be read before anything is added." "适合邮件或网页中的文本。最多 1 MiB，像上传的文件一样保存，在添加任何内容之前你会先看到读取结果。"}}</p>
<button class="btn primary">{{.V.T "Save and preview" "保存并预览"}}</button></form></div>{{end}}
<div class="card"><h2>{{.V.T "Uploads" "已上传"}}</h2>
{{if .Uploads}}<table class="rows"><tr><th>{{.V.T "File" "文件"}}</th><th>{{.V.T "Size" "大小"}}</th><th>{{.V.T "Uploaded" "上传时间"}}</th><th>{{.V.T "By" "上传人"}}</th><th>{{.V.T "Last import" "最近导入"}}</th></tr>
{{range .Uploads}}<tr><td>{{if $.Operator}}<a href="{{$.Base}}/uploads/{{.ID}}">{{.Name}}</a>{{else}}{{.Name}}{{end}}</td><td>{{size .Size}}</td><td class="mut">{{.At.Format "2006-01-02 15:04"}}</td><td>{{call $.Who .By}}</td>
<td>{{with .LastImport}}{{.At.Format "2006-01-02 15:04"}} · {{if .Done}}{{.Added}} {{$.V.T "records" "条记录"}}{{else}}{{$.V.T "not finished" "未完成"}}{{end}}{{end}}</td></tr>{{end}}</table>
{{else}}<p class="mut">{{.V.T "Nothing uploaded yet." "还没有上传文件。"}}</p>{{end}}</div>`))

var uploadBody = template.Must(template.New("upload").Funcs(uploadFuncs).Parse(`
{{define "pick"}}<select name="{{.Name}}"><option value="">{{.None}}</option>{{range .Options}}<option{{if eq . $.Value}} selected{{end}}>{{.}}</option>{{end}}</select>{{end}}
<p><a href="{{.Base}}/uploads">{{.V.T "All uploads" "所有上传"}}</a></p>
<p class="mut">{{size .U.Size}} · {{.V.T "uploaded by" "上传人"}} {{call .Who .U.By}} · {{.U.At.Format "2006-01-02 15:04"}}</p>
{{with .U.LastImport}}<div class="notice warn">{{if .Done}}{{$.V.T "Imported on" "已导入于"}} {{.At.Format "2006-01-02 15:04"}}: {{.Added}} {{$.V.T "records added." "条记录已添加。"}}{{else}}{{$.V.T "An import started on" "一次导入始于"}} {{.At.Format "2006-01-02 15:04"}} {{$.V.T "and didn't finish. It may have added some records." "且未完成，可能已添加部分记录。"}}{{end}}</div>{{end}}
<div class="card"><h2>{{.V.T "Import as conversations" "作为对话导入"}}</h2>
<form method="get" action="{{.Base}}/uploads/{{.U.ID}}">
<label>{{.V.T "Format" "格式"}} <select name="format">{{range .Formats}}<option value="{{.Key}}"{{if eq .Key $.In.Format}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
{{if .Columns}}<label>{{.V.T "User's turn" "用户发言"}} {{template "pick" (.Pick "user_field" .In.UserField)}}</label>
<label>{{.V.T "Reply" "回答"}} {{template "pick" (.Pick "assistant_field" .In.AssistantField)}}</label>
<label>{{.V.T "System prompt" "系统提示"}} {{template "pick" (.Pick "system_field" .In.SystemField)}}</label>
<label>{{.V.T "Category column" "类别列"}} {{template "pick" (.Pick "category_field" .In.CategoryField)}}</label>
<p class="mut">{{.V.T "With a reply chosen, rows without one are skipped. Without one, questions are added for a model to answer later." "选择了回答列时，没有回答的行会被跳过；未选择时，只添加问题，之后由模型回答。"}}</p>{{end}}
{{if .Sessions}}<label>{{.V.T "Tool definitions" "工具定义"}} <select name="tools_upload"><option value="">{{.V.T "Choose an uploaded file" "选择已上传的文件"}}</option>{{range .Others}}<option value="{{.ID}}"{{if eq .ID $.In.ToolsUpload}} selected{{end}}>{{.Name}}</option>{{end}}</select></label>
<label>{{.V.T "Agent harness" "智能体框架"}} <input name="harness" value="{{.In.Harness}}"></label>
<label>{{.V.T "Harness version" "框架版本"}} <input name="harness_version" value="{{.In.HarnessVersion}}"></label>{{end}}
<label>{{.V.T "Category for rows without one" "未分类行的类别"}} <input name="category" value="{{.In.Category}}" list="categories" autocomplete="off"></label>
{{if .Categories}}<datalist id="categories">{{range .Categories}}<option value="{{.}}">{{end}}</datalist><p class="mut">{{.V.T "Choose one the project already uses to keep categories consistent, or type a new one." "选择项目已有的类别以保持一致，或输入新类别。"}}</p>{{end}}
{{if .U.LastImport}}<label><input type="checkbox" name="again" value="true" style="width:auto"> {{.V.T "Import it again: its records are added a second time" "再次导入：其记录会被重复添加"}}</label>{{end}}
<div class="row"><button class="btn">{{.V.T "Preview" "预览"}}</button>
<button class="btn primary" formmethod="post" formaction="{{.Base}}/uploads/{{.U.ID}}/import">{{.V.T "Import" "导入"}}</button></div></form></div>
<div class="card"><h2>{{.V.T "Preview: nothing is added yet" "预览：尚未添加任何内容"}}</h2>
{{if .Problem}}<p>{{.Problem}}</p>{{end}}
{{if .Rows}}<table class="rows"><tr><th>{{.V.T "Line" "行"}}</th><th>{{.V.T "Conversation" "对话"}}</th><th>{{.V.T "Category" "类别"}}</th></tr>
{{range .Rows}}<tr><td>{{.Line}}</td><td>{{if .Problem}}<div class="error">{{$.V.T "Skipped" "跳过"}}: {{.Problem}}</div>{{end}}{{range .Messages}}<div><b>{{.Role}}</b> {{short .Content}}{{range .ToolCalls}} <code>{{.Name}}</code>{{end}}</div>{{end}}</td><td>{{.Category}}</td></tr>{{end}}</table>
{{else if not .Problem}}<p class="mut">{{.V.T "No rows found in this format." "未找到该格式的内容。"}}</p>{{end}}</div>
{{if .Document}}<div class="card"><h2>{{.V.T "Generate questions and answers from it" "从文档生成问答"}}</h2>
<form method="post" action="{{.Base}}/uploads/{{.U.ID}}/generate">
<label>{{.V.T "Pairs per passage" "每段问答数"}} <input type="number" name="per_passage" value="3" min="1" max="20"></label>
<label>{{.V.T "Passages at most (0 for all)" "最多段落数（0 为全部）"}} <input type="number" name="max_passages" value="0" min="0"></label>
<label>{{.V.T "Category" "类别"}} <input name="category" list="categories" autocomplete="off"></label>
<label>{{.V.T "Instructions for the model" "给模型的说明"}} <textarea name="instructions" rows="3"></textarea></label>
<p class="mut">{{.V.T "It first works out what this will cost; you confirm before anything is spent." "会先估算费用，你确认后才会开始花费。"}}</p>
<button class="btn primary">{{.V.T "Work out the cost" "估算费用"}}</button></form></div>{{end}}
<div class="card"><form method="post" action="{{.Base}}/uploads/{{.U.ID}}/delete"><p class="mut">{{.V.T "Deleting the file keeps the records imported from it." "删除文件不会删除已导入的记录。"}}</p>
<button class="btn">{{.V.T "Delete the file" "删除文件"}}</button></form></div>`))

// uploadData is what an upload's page shows.
type uploadData struct {
	Who func(string) string // names a person
	// Categories are those the project's records use, suggested for the category.
	Categories []string
	V          module.View
	Base       string
	U          *uploads.Upload
	In         importInputs
	Formats    []struct{ Key, Label string }
	Columns    []string
	Sessions   bool
	Others     []*uploads.Upload
	Document   bool
	Rows       []sourcing.PreviewRow
	Problem    string
}

type pick struct {
	Name, Value, None string
	Options           []string
}

func (d uploadData) Pick(name, value string) pick {
	return pick{name, value, d.V.T("(none)", "（无）"), d.Columns}
}

// importFields are the import form's fields, named as the job's inputs are.
var importFields = []string{"format", "system_field", "user_field", "assistant_field", "category_field", "category", "tools_upload", "harness", "harness_version"}

// importForm reads the import form for an upload.
func importForm(id string, v url.Values) importInputs {
	in := map[string]any{"upload": id, "again": v.Get("again") == "true"}
	for _, f := range importFields {
		in[f] = v.Get(f)
	}
	b, _ := json.Marshal(in)
	var x importInputs
	json.Unmarshal(b, &x)
	if x.Format != "csv" && x.Format != "jsonl" { // columns chosen before the format was changed
		x.SystemField, x.UserField, x.AssistantField, x.CategoryField = "", "", "", ""
	}
	if !sessionFormat(x.Format) {
		x.ToolsUpload, x.Harness, x.HarnessVersion = "", "", ""
	}
	return x
}

// guessColumns chooses the columns with usual names, for a first look at a file.
func guessColumns(x *importInputs, cols []string) {
	find := func(names ...string) string {
		for _, n := range names {
			for _, c := range cols {
				if strings.EqualFold(c, n) {
					return c
				}
			}
		}
		return ""
	}
	x.CategoryField = find("category", "topic", "类别", "分类")
	if x.Format == "jsonl" && slices.Contains(cols, "messages") {
		return // whole conversations
	}
	x.UserField = find("user", "question", "prompt", "input", "instruction", "问题", "提问")
	x.AssistantField = find("assistant", "answer", "response", "reply", "output", "completion", "答案", "回答")
	x.SystemField = find("system", "系统提示")
}

// scopedPage is an operator's or member's project page with the project's folder.
func (s *Server) scopedPage(w http.ResponseWriter, r *http.Request, need Need) (q *Req, v module.View, sc jobScope, ok bool) {
	if q, v, ok = s.pageProject(w, r, need); !ok {
		return
	}
	sc, err := s.jobScope(q)
	if err != nil {
		s.Page(w, r, v, module.Page{Title: v.T("Uploads", "上传"), Section: "jobs", Error: err.Error()})
		return q, v, sc, false
	}
	return q, v, sc, true
}

func (s *Server) uploadsPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedSee)
	if !ok {
		return
	}
	us, err := sc.uploads().List()
	page := module.Page{Title: v.T("Uploads", "上传") + " · " + q.Project.Name, Section: "jobs", Notice: r.URL.Query().Get("notice"), Error: r.URL.Query().Get("error")}
	var b bytes.Buffer
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	if err == nil {
		err = uploadsBody.Execute(&b, map[string]any{"V": v, "Base": base, "Links": links(v, base), "Uploads": us, "Who": s.whoIs(r.Context(), q.Caller.TenantID), "Operator": q.Roles.Operate, "PasteKinds": pasteChoices(v), "Demo": s.demoOffer(v, q, sc)})
	}
	if err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

func (s *Server) uploadsPost(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name) + "/uploads"
	u, existed, err := receiveUpload(w, r, sc, q.Author.Name)
	if err != nil {
		redirect(w, r, base, "error", err.Error())
		return
	}
	notice := v.T("Uploaded. Check how it will be read, then import it.", "已上传。请检查读取结果，然后导入。")
	if existed {
		notice = v.T("This project already has this file.", "该项目已有此文件。")
	}
	redirect(w, r, base+"/"+u.ID, "notice", notice)
}

func (s *Server) uploadPage(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	u, err := sc.uploads().Get(r.PathValue("upload"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	d := uploadData{V: v, Base: jobsBase(q.Caller.TenantID, q.Project.Name), U: u, In: importForm(u.ID, query), Document: isDocument(u.Name), Who: s.whoIs(r.Context(), q.Caller.TenantID)}
	d.Categories, _ = q.Store.Categories(r.Context())
	for _, f := range [][3]string{{"csv", "CSV", "CSV"}, {"jsonl", "JSONL", "JSONL"}, {"transcript", "Plain-text transcript", "纯文本对话记录"},
		{"openai-tools", "Agent sessions (OpenAI tools)", "智能体会话（OpenAI 工具格式）"}, {"anthropic", "Agent sessions (Anthropic)", "智能体会话（Anthropic 格式）"}} {
		d.Formats = append(d.Formats, struct{ Key, Label string }{f[0], v.T(f[1], f[2])})
	}
	first := !query.Has("format")
	if first {
		if d.In.Format = sourcing.FormatOf(u.Name); d.In.Format == "" {
			d.In.Format = "jsonl"
		}
	}
	d.Sessions = sessionFormat(d.In.Format)
	if _, f, err := sc.uploads().Open(u.ID); err == nil {
		d.Columns, err = sourcing.Columns(f, d.In.Format)
		f.Close()
		if err != nil {
			d.Problem = err.Error()
		}
	}
	if first {
		guessColumns(&d.In, d.Columns)
	}
	if d.Sessions {
		us, _ := sc.uploads().List()
		d.Others = slices.DeleteFunc(us, func(x *uploads.Upload) bool { return x.ID == u.ID })
	}
	if d.Problem == "" {
		if d.Rows, err = sc.preview(u, d.In, previewRows); err != nil {
			d.Problem = strings.TrimPrefix(err.Error(), errInvalidInputs.Error()+": ")
		}
	}
	page := module.Page{Title: u.Name, Section: "jobs", Notice: query.Get("notice"), Error: query.Get("error")}
	var b bytes.Buffer
	if err := uploadBody.Execute(&b, d); err != nil {
		page.Error = err.Error()
	}
	page.Body = template.HTML(b.String())
	s.Page(w, r, v, page)
}

// startFromUpload starts a job for an upload's page and goes to it, or back with the problem
// and what was chosen.
func (s *Server) startFromUpload(w http.ResponseWriter, r *http.Request, q *Req, v module.View, kind string, in any, keep url.Values) {
	base := jobsBase(q.Caller.TenantID, q.Project.Name)
	b, _ := json.Marshal(in)
	j, err := s.startJob(r.Context(), q, kind, b)
	if err != nil {
		keep.Set("error", strings.TrimPrefix(err.Error(), errInvalidInputs.Error()+": "))
		http.Redirect(w, r, base+"/uploads/"+url.PathEscape(r.PathValue("upload"))+"?"+keep.Encode(), http.StatusSeeOther)
		return
	}
	redirect(w, r, base+"/jobs/"+j.ID, "notice", v.T("Started.", "已启动。"))
}

func (s *Server) uploadImport(w http.ResponseWriter, r *http.Request) {
	q, v, _, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	r.ParseForm()
	keep := url.Values{}
	for _, f := range importFields {
		keep.Set(f, r.PostForm.Get(f))
	}
	s.startFromUpload(w, r, q, v, "source.import", importForm(r.PathValue("upload"), r.PostForm), keep)
}

func (s *Server) uploadGenerate(w http.ResponseWriter, r *http.Request) {
	q, v, _, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	in := map[string]any{"uploads": []string{r.PathValue("upload")}, "category": r.FormValue("category"), "instructions": r.FormValue("instructions")}
	for _, f := range []string{"per_passage", "max_passages"} {
		if t := strings.TrimSpace(r.FormValue(f)); t != "" {
			n, err := strconv.Atoi(t)
			if err != nil || n < 0 {
				redirect(w, r, jobsBase(q.Caller.TenantID, q.Project.Name)+"/uploads/"+url.PathEscape(r.PathValue("upload")), "error", v.T("Give whole numbers.", "请输入整数。"))
				return
			}
			in[f] = n
		}
	}
	s.startFromUpload(w, r, q, v, "source.generate.docs", in, url.Values{})
}

func (s *Server) uploadDelete(w http.ResponseWriter, r *http.Request) {
	q, v, sc, ok := s.scopedPage(w, r, NeedOperate)
	if !ok {
		return
	}
	base := jobsBase(q.Caller.TenantID, q.Project.Name) + "/uploads"
	if err := sc.deleteUpload(r.PathValue("upload")); err != nil {
		redirect(w, r, base, "error", err.Error())
		return
	}
	redirect(w, r, base, "notice", v.T("Deleted.", "已删除。"))
}
