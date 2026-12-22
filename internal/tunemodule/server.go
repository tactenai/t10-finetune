// Package tunemodule is Tacten Tune as a t10 module: the routes every module answers (from
// t10-modkit's module package), its ontology and agent tools, and its web app, over the
// tenant-scoped curation store and the artifact volume.
package tunemodule

import (
	"context"
	"net/http"
	"net/url"

	"github.com/xiant10/t10-modkit/module"
	o "github.com/xiant10/t10-modkit/ontology"
	"github.com/xiant10/t10-modkit/ontology/proposals"
	"github.com/xiant10/t10-modkit/ontology/undo"

	"t10-finetune/internal/artifacts"
	"t10-finetune/internal/curation"
	"t10-finetune/internal/reviewapp"
)

const (
	// ModuleID is the module's ID: its folder in a project, and its actions' prefix.
	ModuleID = "tune"
	// Service is its Compose service and auth-server account.
	Service = "t10-tune"
)

// Server is the module's HTTP service.
type Server struct {
	module.Module
	// Root is the store's root handle; every request works through Root.For(its scope).
	Root *curation.Store
	// Files is where projects' files are (the artifact volume).
	Files artifacts.Store
	// review is the review app, drawn in the frame; reviewPages serves it per project.
	review *reviewapp.Server
	// personRoutes are the routes only a person may use (every decision, build, run and
	// setting); an agent's delegated token is refused on each. Tests walk this list.
	personRoutes []string
	// names caches each tenant's people's names for a short while, so pages that name people
	// don't each wait on auth-server.
	names nameCache
}

// person registers a route only a person may use. Its handler checks who through s.project or
// s.person, which refuse agents; the list lets tests prove it for every route.
func (s *Server) personRoute(m *http.ServeMux, pattern string, h http.HandlerFunc) {
	s.personRoutes = append(s.personRoutes, pattern)
	m.HandleFunc(pattern, h)
}

// New makes the server. access is auth-server (module.NewAccess) or, in tests, module.Fake.
func New(root *curation.Store, files artifacts.Store, access module.Access, publicURL string) *Server {
	s := &Server{Root: root, Files: files}
	s.Module = module.Module{
		ID: ModuleID, Service: Service, Label: "Tacten Tune", LabelZH: "模型微调", PublicURL: publicURL,
		Sections: sections(), Access: access,
	}
	s.Tools = s.tools()
	rv, err := reviewapp.NewEmbedded(s.drawReview)
	if err != nil {
		panic(err) // the embedded templates are part of the binary
	}
	s.review = rv
	// The ontology's drafts and undo entries live beside the store in Postgres (Migrate makes
	// their tables); without a store, as in some tests, in memory.
	var props o.ProposalStore = &proposals.Memory{}
	var undos o.UndoStore = &undo.Memory{}
	if root != nil && root.Pool() != nil {
		props = proposals.Postgres{Pool: root.Pool(), Schema: root.Schema()}
		undos = undo.Postgres{Pool: root.Pool(), Schema: root.Schema()}
	}
	s.newOntology(props, undos)
	if root != nil {
		s.Notifier = notifier{s}
		s.Ping = root.Ping
	} else {
		s.Ping = func(context.Context) error { return nil }
	}
	return s
}

// Handler serves every route. What every module answers comes from module.Register, except
// /v1/access, which this module answers itself to add the person's projects and roles.
func (s *Server) Handler() http.Handler {
	inner := http.NewServeMux()
	s.Register(inner)
	inner.HandleFunc("GET /{$}", s.root)
	inner.HandleFunc("GET /t/{tenant}/{$}", s.home)
	s.personRoutes = nil
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/review/", s.reviewPages)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/review/", s.reviewPages)
	s.personRoute(inner, "GET /v1/projects/{project}", s.projectInfo)
	s.personRoute(inner, "POST /v1/projects/{project}/records/{id}/state", s.setState)
	s.personRoute(inner, "POST /v1/projects", s.apiCreateProject)
	s.personRoute(inner, "PUT /v1/projects/{project}/members", s.apiSetMembers)
	s.personRoute(inner, "POST /v1/projects/{project}/archive", s.apiArchive)
	s.personRoute(inner, "POST /v1/projects/{project}/import", s.importProject)
	s.personRoute(inner, "POST /v1/projects/{project}/jobs", s.apiStartJob)
	s.personRoute(inner, "GET /v1/projects/{project}/jobs", s.apiJobs)
	s.personRoute(inner, "GET /v1/projects/{project}/jobs/{job}", s.apiJob)
	s.personRoute(inner, "POST /v1/projects/{project}/jobs/{job}/confirm", s.apiConfirmJob)
	s.personRoute(inner, "POST /v1/projects/{project}/jobs/{job}/cancel", s.apiCancelJob)
	s.personRoute(inner, "GET /t/{tenant}/jobs", s.tenantJobs)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}", s.overviewPage)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/jobs", s.jobsPage)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/start/{kind}", s.jobFormPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/start/{kind}", s.jobFormStart)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/jobs/{job}", s.jobPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/jobs/{job}/confirm", s.jobConfirm)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/jobs/{job}/cancel", s.jobCancel)
	s.personRoute(inner, "POST /v1/projects/{project}/uploads", s.apiUpload)
	s.personRoute(inner, "GET /v1/projects/{project}/uploads", s.apiUploads)
	s.personRoute(inner, "DELETE /v1/projects/{project}/uploads/{upload}", s.apiDeleteUpload)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/uploads", s.uploadsPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/uploads", s.uploadsPost)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/uploads/paste", s.uploadsPaste)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/uploads/demo", s.uploadsDemo)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/uploads/{upload}", s.uploadPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/uploads/{upload}/import", s.uploadImport)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/uploads/{upload}/generate", s.uploadGenerate)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/uploads/{upload}/delete", s.uploadDelete)
	s.personRoute(inner, "GET /v1/projects/{project}/run-settings", s.apiRunSettings)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/run-settings", s.runSettingsIndex)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/run-settings/new", s.runSettingsNew)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/run-settings/new", s.runSettingsSave)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/run-settings/{name}", s.runSettingsPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/run-settings/{name}", s.runSettingsSave)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/run-settings/{name}/delete", s.runSettingsDelete)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/model-settings", s.modelSettingsPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/model-settings", s.modelSettingsSave)
	s.personRoute(inner, "GET /t/{tenant}/projects", s.projectsPage)
	s.personRoute(inner, "GET /t/{tenant}/datasets", s.artifactPage(curation.ArtifactDataset, "datasets", "Datasets", "数据集",
		[]column{{"version", "Version", "版本"}, {"train", "Train", "训练集"}, {"val", "Validation", "验证集"}, {"test", "Test", "测试集"}},
		"No dataset versions yet. An operator builds one from approved records.", "还没有数据集版本。操作员可以用已通过的记录生成。", fineTuneAction))
	s.personRoute(inner, "GET /t/{tenant}/runs", s.artifactPage(curation.ArtifactRun, "runs", "Runs", "微调任务",
		[]column{{"run_id", "Run", "任务"}, {"status", "Status", "状态"}, {"provider", "Provider", "服务商"}, {"base_model", "Base model", "基座模型"}, {"dataset_version", "Dataset", "数据集"}},
		"No runs yet.", "还没有微调任务。", runLinkAction))
	s.personRoute(inner, "GET /t/{tenant}/evaluations", s.resultsList(curation.ArtifactEvaluation))
	s.personRoute(inner, "GET /t/{tenant}/models", s.resultsList(curation.ArtifactModel))
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/runs/{run}", s.runPage)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/evaluations/{run}", s.evaluationPage)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/compare", s.comparePage)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/evaluations/{run}/examples", s.examplesPage)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/models/{run}", s.modelPage)
	s.personRoute(inner, "GET /t/{tenant}/admin", s.adminPage)
	s.personRoute(inner, "POST /t/{tenant}/admin/projects", s.adminCreate)
	s.personRoute(inner, "GET /t/{tenant}/p/{project}/settings", s.settingsPage)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/settings/members", s.settingsMembers)
	s.personRoute(inner, "POST /t/{tenant}/p/{project}/settings/archive", s.settingsArchive)
	outer := http.NewServeMux()
	outer.HandleFunc("GET /v1/access", s.access)
	outer.Handle("/", inner)
	return outer
}

// root is the app's bare address: its home in the person's tenant.
func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	c, ok := s.personPage(w, r)
	if !ok {
		return
	}
	http.Redirect(w, r, "/t/"+url.PathEscape(c.TenantID)+"/", http.StatusSeeOther)
}

func sections() []module.Section {
	operator := func(c module.Caller) bool { return has(c, PermOperate) }
	return []module.Section{
		{Key: "review", To: "", Label: "Review", LabelZH: "审核", Group: "daily",
			Icon: `<path d="M22 12h-6l-2 3h-4l-2-3H2"/><path d="M5.45 5.11L2 12v6a2 2 0 002 2h16a2 2 0 002-2v-6l-3.45-6.89A2 2 0 0016.76 4H7.24a2 2 0 00-1.79 1.11z"/>`},
		{Key: "projects", To: "projects", Label: "Projects", LabelZH: "项目", Group: "records",
			Icon: `<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`},
		{Key: "datasets", To: "datasets", Label: "Datasets", LabelZH: "数据集", Group: "records",
			Icon: `<ellipse cx="12" cy="5" rx="8" ry="3"/><path d="M4 5v14c0 1.7 3.6 3 8 3s8-1.3 8-3V5"/><path d="M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3"/>`},
		{Key: "evaluations", To: "evaluations", Label: "Evaluations", LabelZH: "评估", Group: "records",
			Icon: `<path d="M9 11l3 3 8-8"/><path d="M20 12v7a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h9"/>`},
		{Key: "models", To: "models", Label: "Models", LabelZH: "模型", Group: "records",
			Icon: `<path d="M12 2l9 5v10l-9 5-9-5V7z"/><path d="M12 22V12M21 7l-9 5-9-5"/>`},
		{Key: "runs", To: "runs", Label: "Runs", LabelZH: "微调任务", Group: "setup", Allowed: operator,
			Icon: `<path d="M5 3l14 9-14 9V3z"/>`},
		{Key: "jobs", To: "jobs", Label: "Jobs", LabelZH: "作业", Group: "setup", Allowed: operator,
			Icon: `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9h10M7 13h6"/>`},
		{Key: "admin", To: "admin", Label: "Set up", LabelZH: "设置", Group: "setup",
			Allowed: func(c module.Caller) bool { return has(c, PermAdmin) },
			Icon:    `<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>`},
	}
}
