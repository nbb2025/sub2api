package service

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func emailPlainText(body string) string {
	document, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return ""
	}

	var text strings.Builder
	writeEmailText(&text, document, false)
	var lines []string
	for _, line := range strings.Split(text.String(), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" && (len(lines) == 0 || lines[len(lines)-1] == "") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func writeEmailText(text *strings.Builder, node *html.Node, preserveLines bool) {
	switch node.Type {
	case html.TextNode:
		value := node.Data
		if !preserveLines {
			value = strings.ReplaceAll(strings.ReplaceAll(value, "\r", " "), "\n", " ")
		}
		text.WriteString(value)
		return
	case html.ElementNode:
		if emailElementHidden(node) {
			return
		}
	case html.DocumentNode:
	default:
		return
	}

	var end string
	switch node.DataAtom {
	case atom.Head, atom.Script, atom.Style, atom.Template, atom.Svg:
		return
	case atom.Img:
		text.WriteString(emailElementAttribute(node, "alt"))
		return
	case atom.Br, atom.Hr:
		text.WriteByte('\n')
		return
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6,
		atom.P, atom.Div, atom.Section, atom.Blockquote, atom.Table, atom.Ul, atom.Ol, atom.Pre:
		text.WriteString("\n\n")
		end = "\n\n"
	case atom.Tr:
		text.WriteByte('\n')
		end = "\n"
	case atom.Li:
		text.WriteString("\n- ")
		end = "\n"
	case atom.Td, atom.Th:
		end = " "
	}

	start := text.Len()
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		writeEmailText(text, child, preserveLines || node.DataAtom == atom.Pre)
	}
	if node.DataAtom == atom.A {
		href := strings.TrimSpace(emailElementAttribute(node, "href"))
		label := strings.TrimSpace(text.String()[start:])
		if emailTextLink(href) && label != href {
			if label == "" {
				text.WriteString(href)
			} else {
				text.WriteString(" (" + href + ")")
			}
		}
	}
	text.WriteString(end)
}

func emailElementHidden(node *html.Node) bool {
	for _, attribute := range node.Attr {
		switch attribute.Key {
		case "hidden":
			return true
		case "style":
			for _, rule := range strings.Split(attribute.Val, ";") {
				name, value, ok := strings.Cut(rule, ":")
				if !ok || !strings.EqualFold(strings.TrimSpace(name), "display") {
					continue
				}
				value, _, _ = strings.Cut(value, "!")
				if strings.EqualFold(strings.TrimSpace(value), "none") {
					return true
				}
			}
		}
	}
	return false
}

func emailElementAttribute(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func emailTextLink(href string) bool {
	link, err := url.Parse(href)
	if err != nil || strings.ContainsAny(href, "\r\n\t") {
		return false
	}
	switch strings.ToLower(link.Scheme) {
	case "https", "http":
		return link.Host != ""
	case "mailto":
		return link.Opaque != ""
	case "":
		return strings.HasPrefix(href, "/") && link.Host == ""
	default:
		return false
	}
}
