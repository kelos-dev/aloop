package console

import (
	"bytes"
	"html/template"
	"net/url"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var messageMarkdown = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	// Handle time ranges before Goldmark's strikethrough parser (priority 500).
	goldmark.WithParserOptions(parser.WithInlineParsers(util.Prioritized(literalTilde{}, 499))),
	goldmark.WithRendererOptions(html.WithHardWraps(), renderer.WithNodeRenderers(util.Prioritized(messageRenderer{}, 100))),
)

func renderMarkdown(text string) (template.HTML, error) {
	var body bytes.Buffer
	if err := messageMarkdown.Convert([]byte(text), &body); err != nil {
		return "", err
	}
	// Only the renderer supplies markup. Message HTML stays escaped.
	return template.HTML(body.String()), nil
}

type literalTilde struct{}

func (literalTilde) Trigger() []byte { return []byte{'~'} }

func (literalTilde) Parse(_ ast.Node, block text.Reader, _ parser.Context) ast.Node {
	line, segment := block.PeekLine()
	if bytes.HasPrefix(line, []byte("~~")) {
		return nil
	}
	block.Advance(1)
	return ast.NewTextSegment(segment.WithStop(segment.Start + 1))
}

type messageRenderer struct{}

func (messageRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, renderLiteralHTML)
	reg.Register(ast.KindHTMLBlock, renderLiteralHTML)
	reg.Register(ast.KindLink, renderDestination)
	reg.Register(ast.KindImage, renderDestination)
	reg.Register(ast.KindAutoLink, renderDestination)
}

func renderLiteralHTML(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	literal := util.EscapeHTML(node.Text(source))
	if node.Kind() == ast.KindHTMLBlock {
		w.WriteString("<pre>")
		w.Write(literal)
		_, err := w.WriteString("</pre>\n")
		return ast.WalkContinue, err
	}
	_, err := w.Write(literal)
	return ast.WalkContinue, err
}

func renderDestination(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	var dest []byte
	switch n := node.(type) {
	case *ast.AutoLink:
		dest = util.URLEscape(n.URL(source), false)
	case *ast.Link:
		dest = util.URLEscape(n.Destination, true)
	case *ast.Image:
		dest = util.URLEscape(n.Destination, true)
	}
	hasLabel := node.HasChildren() && !bytes.Equal(node.Text(source), dest)
	if entering {
		if !hasLabel {
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	}

	if hasLabel {
		w.WriteString(" (")
	}
	escaped := util.EscapeHTML(dest)
	u, err := url.Parse(string(dest))
	if err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" {
		w.WriteString(`<a rel="noreferrer" href="`)
		w.Write(escaped)
		w.WriteString(`">`)
		w.Write(escaped)
		w.WriteString("</a>")
	} else {
		w.Write(escaped)
	}
	if hasLabel {
		w.WriteByte(')')
	}
	return ast.WalkContinue, nil
}
