package tunemodule

import (
	"html/template"
	"net/http"

	"github.com/xiant10/t10-modkit/module"
)

// fullWidth lets a page's cards and tables use the whole width beside the menu; the frame
// would otherwise centre them in a column of 1,180px.
const fullWidth = `<style>main.page > * { max-width: none; }</style>`

// Page draws a page in the frame, using the full width of the screen.
func (s *Server) Page(w http.ResponseWriter, r *http.Request, v module.View, p module.Page) {
	p.Body = template.HTML(fullWidth) + p.Body
	s.Module.Page(w, r, v, p)
}
