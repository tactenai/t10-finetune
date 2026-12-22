package tunemodule

import (
	"context"

	"github.com/xiant10/t10-modkit/module"

	"t10-finetune/internal/curation"
)

// An empty Datasets, Runs, Evaluations or Models page says, for each project the person
// operates, what to do next to fill it, with a link to the page where it is done.

type nextStep struct {
	Project, Text, Href, Label string
	Also                       []link
}

// nextSteps are the next steps towards a kind of result (curation.Artifact*), one per project
// the person operates.
func (s *Server) nextSteps(ctx context.Context, v module.View, c module.Caller, kind string) []nextStep {
	var out []nextStep
	s.eachProject(ctx, c, func(q *Req) error {
		if !q.Roles.Operate {
			return nil
		}
		sc, err := s.jobScope(q)
		if err != nil {
			return nil
		}
		if st, ok := s.nextStep(ctx, v, q, sc, kind); ok {
			out = append(out, st)
		}
		return nil
	})
	return out
}

// nextStep is the project's next step when it comes before the list's own stage, so an empty
// list says what leads to it.
func (s *Server) nextStep(ctx context.Context, v module.View, q *Req, sc jobScope, kind string) (nextStep, bool) {
	until := map[string]string{curation.ArtifactDataset: stageDataset, curation.ArtifactRun: stageTrain,
		curation.ArtifactModel: stageTrain, curation.ArtifactEvaluation: stageEvaluate}[kind]
	st := s.readProjectState(ctx, q, sc).next(v, q)
	if until == "" || stageIndex(st.Stage) > stageIndex(until) {
		return nextStep{}, false
	}
	return nextStep{Project: q.Project.Name, Text: st.Text + " " + st.Who, Href: st.Href, Label: st.Label, Also: st.Also}, true
}

func shortVersion(v string) string {
	if len(v) > 12 {
		return v[:12]
	}
	return v
}

// nextStepsTable is drawn under an empty list.
const nextStepsTable = `{{if .Next}}<p>{{.V.T "Next steps:" "下一步："}}</p><table class="rows">{{range .Next}}<tr><td>{{.Project}}</td><td>{{.Text}}</td><td>{{if .Href}}<a class="button primary" href="{{.Href}}">{{.Label}}</a>{{end}}{{range .Also}} <a href="{{.Href}}">{{.Label}}</a>{{end}}</td></tr>{{end}}</table>{{end}}`
