// Package views holds the HTML, CSS and JS that are embedded into the binary:
// home/ is the search page, admin/ is the control panel.
package views

import "embed"

//go:embed home admin
var FS embed.FS
