package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxSVGImageBytes     = 512 << 10
	maxSVGPathBytes      = 64 << 10
	maxSVGElementCount   = 1000
	maxSVGAttributeCount = 64
	maxSVGCoordinate     = 1_000_000
)

var (
	safeSVGElements = map[string]struct{}{
		"svg": {}, "g": {}, "path": {}, "rect": {}, "circle": {}, "ellipse": {},
		"polygon": {}, "polyline": {}, "line": {},
	}
	safeSVGAttributes = map[string]struct{}{
		"xmlns": {}, "viewbox": {}, "width": {}, "height": {}, "x": {}, "y": {}, "cx": {}, "cy": {},
		"r": {}, "rx": {}, "ry": {}, "d": {}, "fill": {}, "fill-rule": {}, "clip-rule": {},
		"stroke": {}, "stroke-width": {}, "points": {}, "x1": {}, "x2": {}, "y1": {}, "y2": {}, "transform": {},
	}
	svgNumberPattern = regexp.MustCompile(`[-+]?(?:[0-9]*\.)?[0-9]+(?:[eE][-+]?[0-9]+)?`)
)

// sanitizeHTMLSVG limits SVG to bounded vector primitives without external resources.
func sanitizeHTMLSVG(data []byte) ([]byte, error) {
	if len(data) == 0 || len(data) > maxSVGImageBytes {
		return nil, fmt.Errorf("SVG exceeds %d bytes", maxSVGImageBytes)
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	var output bytes.Buffer
	encoder := xml.NewEncoder(&output)
	var elements []string
	var skippedDepth int
	var elementCount int
	var rootFound bool
	for {
		token, err := decoder.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			if skippedDepth > 0 {
				skippedDepth++
				continue
			}
			name := strings.ToLower(token.Name.Local)
			if _, allowed := safeSVGElements[name]; !allowed {
				skippedDepth = 1
				continue
			}
			elementCount++
			if elementCount > maxSVGElementCount || len(token.Attr) > maxSVGAttributeCount {
				return nil, fmt.Errorf("SVG element limits exceeded")
			}
			if len(elements) == 0 {
				if name != "svg" || rootFound {
					return nil, fmt.Errorf("SVG root element is invalid")
				}
				rootFound = true
			}
			token.Name.Local = name
			attributes := token.Attr[:0]
			for _, attribute := range token.Attr {
				key := strings.ToLower(attribute.Name.Local)
				if _, allowed := safeSVGAttributes[key]; !allowed {
					continue
				}
				attribute.Name.Local = key
				if key == "viewbox" {
					attribute.Name.Local = "viewBox"
				}
				if (key == "fill" || key == "stroke") && strings.Contains(strings.ToLower(attribute.Value), "url(") {
					continue
				}
				if key == "d" && len(attribute.Value) > maxSVGPathBytes {
					return nil, fmt.Errorf("SVG path exceeds size limit")
				}
				if key == "points" && len(attribute.Value) > maxSVGPathBytes {
					return nil, fmt.Errorf("SVG points exceed size limit")
				}
				if key == "transform" {
					if _, err := parseSVGTranslate(attribute.Value); err != nil {
						continue
					}
				}
				if numericSVGAttribute(key) && !validSVGNumbers(attribute.Value, key == "viewbox") {
					return nil, fmt.Errorf("SVG numeric attribute is outside limits")
				}
				if key == "d" || key == "points" {
					if !validSVGNumbers(attribute.Value, false) {
						return nil, fmt.Errorf("SVG path coordinates are outside limits")
					}
				}
				attributes = append(attributes, attribute)
			}
			token.Attr = attributes
			if name == "svg" {
				if err := validateSVGDimensions(token.Attr); err != nil {
					return nil, err
				}
			}
			elements = append(elements, name)
			if err := encoder.EncodeToken(token); err != nil {
				return nil, err
			}
		case xml.EndElement:
			if skippedDepth > 0 {
				skippedDepth--
				continue
			}
			if len(elements) == 0 || elements[len(elements)-1] != strings.ToLower(token.Name.Local) {
				return nil, fmt.Errorf("SVG element nesting is invalid")
			}
			elements = elements[:len(elements)-1]
			token.Name.Local = strings.ToLower(token.Name.Local)
			if err := encoder.EncodeToken(token); err != nil {
				return nil, err
			}
		case xml.CharData:
			if skippedDepth == 0 && strings.TrimSpace(string(token)) != "" {
				return nil, fmt.Errorf("SVG text nodes are unsupported")
			}
		case xml.Directive:
			return nil, fmt.Errorf("SVG directives are unsupported")
		case xml.Comment, xml.ProcInst:
			continue
		}
	}
	if !rootFound || len(elements) != 0 || skippedDepth != 0 {
		return nil, fmt.Errorf("SVG document is incomplete")
	}
	if err := encoder.Flush(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

// validateSVGDimensions rejects oversized coordinate systems that Ogre may allocate.
func validateSVGDimensions(attributes []xml.Attr) error {
	var viewbox string
	var width, height float64
	for _, attribute := range attributes {
		switch strings.ToLower(attribute.Name.Local) {
		case "viewbox":
			viewbox = attribute.Value
		case "width":
			width = parseSVGDimension(attribute.Value)
		case "height":
			height = parseSVGDimension(attribute.Value)
		}
	}
	if viewbox != "" {
		if !validSVGNumbers(viewbox, true) {
			return fmt.Errorf("SVG viewBox is invalid")
		}
		values := svgNumberPattern.FindAllString(viewbox, -1)
		width, _ = strconv.ParseFloat(values[2], 64)
		height, _ = strconv.ParseFloat(values[3], 64)
	}
	if width <= 0 || height <= 0 || width > maxRemoteImageDimension || height > maxRemoteImageDimension || width*height > maxHTMLPixels {
		return fmt.Errorf("SVG dimensions exceed limits")
	}
	return nil
}

// parseSVGDimension accepts bounded unitless and pixel dimensions.
func parseSVGDimension(value string) float64 {
	value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "px"))
	dimension, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(dimension) || math.IsInf(dimension, 0) {
		return 0
	}
	return dimension
}

// validSVGNumbers checks numeric coordinates against finite, bounded ranges.
func validSVGNumbers(value string, exactViewBox bool) bool {
	values := svgNumberPattern.FindAllString(value, -1)
	if len(values) == 0 || exactViewBox && len(values) != 4 {
		return false
	}
	for index, raw := range values {
		number, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number) > maxSVGCoordinate {
			return false
		}
		if exactViewBox && index >= 2 && number <= 0 {
			return false
		}
	}
	return true
}

// numericSVGAttribute identifies SVG attributes parsed as coordinates or lengths.
func numericSVGAttribute(key string) bool {
	switch key {
	case "viewbox", "width", "height", "x", "y", "cx", "cy", "r", "rx", "ry", "stroke-width", "x1", "x2", "y1", "y2":
		return true
	default:
		return false
	}
}

// parseSVGTranslate accepts the translate subset used by Ogre's embedded SVG rasterizer.
func parseSVGTranslate(value string) ([]float64, error) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "translate(") || !strings.HasSuffix(value, ")") {
		return nil, fmt.Errorf("unsupported SVG transform")
	}
	parts := strings.Fields(strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(value, "translate("), ")"), ",", " "))
	if len(parts) < 1 || len(parts) > 2 {
		return nil, fmt.Errorf("invalid SVG translation")
	}
	values := make([]float64, len(parts))
	for index, part := range parts {
		number, err := strconv.ParseFloat(part, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number) > maxSVGCoordinate {
			return nil, fmt.Errorf("SVG translation is outside limits")
		}
		values[index] = number
	}
	return values, nil
}
