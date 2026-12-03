package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-playground/validator/v10"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// defaultFontSize 是默认文字字号
	defaultFontSize = 30
	// defaultCanvasWidth 是默认输出画布宽度
	defaultCanvasWidth = 1000
	// maxTextBytes 限制单次渲染请求的 UTF-8 字节数
	maxTextBytes = 1 << 20
)

// imageRequest 保存两种能力共用的内容和画布参数
type imageRequest struct {
	Content       string // 纯文本或 Markdown 原文
	canvasOptions        // 两种能力的公共选项
}

// canvasOptions 是两种请求共用的可选参数
type canvasOptions struct {
	FontSize  int    `json:"font_size" validate:"gte=12,lte=72"`   // 字号
	Width     int    `json:"width" validate:"gte=240,lte=1920"`    // 画布宽度
	AutoWidth bool   `json:"auto_width"`                           // 按内容收窄画布
	FontColor string `json:"font_color" validate:"len=7,hexcolor"` // 文字颜色
	BGColor   string `json:"bg_color" validate:"len=7,hexcolor"`   // 背景颜色
}

// requestValidator 复用结构体标签校验缓存
var requestValidator = validator.New()

// decodeRequest 严格解码 JSON，检查输入字段与能力匹配并应用默认参数
func decodeRequest(payload []byte, markdown bool) (imageRequest, error) {
	var request imageRequest
	if len(payload) == 0 || len(payload) > maxTextBytes || !utf8.Valid(payload) {
		return request, status.Error(codes.InvalidArgument, "请求载荷为空、过大或不是有效 UTF-8")
	}

	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var err error
	if markdown {
		wire := struct {
			*canvasOptions
			Markdown string `json:"markdown"`
		}{canvasOptions: &request.canvasOptions}
		err = decoder.Decode(&wire)
		request.Content = wire.Markdown
	} else {
		wire := struct {
			*canvasOptions
			Text string `json:"text"`
		}{canvasOptions: &request.canvasOptions}
		err = decoder.Decode(&wire)
		request.Content = wire.Text
	}
	if err != nil {
		return request, status.Error(codes.InvalidArgument, "请求载荷不符合图片渲染 JSON 契约")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return request, status.Error(codes.InvalidArgument, "请求载荷包含多余 JSON 内容")
	}
	if strings.TrimSpace(request.Content) == "" {
		return request, status.Error(codes.InvalidArgument, "渲染内容不能为空")
	}

	if request.FontSize == 0 {
		request.FontSize = defaultFontSize
	}
	if request.Width == 0 {
		request.Width = defaultCanvasWidth
	}
	if request.FontColor == "" {
		request.FontColor = "#202124"
	}
	if request.BGColor == "" {
		request.BGColor = "#FFFFFF"
	}
	if err := requestValidator.Struct(request.canvasOptions); err != nil {
		return request, status.Error(codes.InvalidArgument, "文本字段无效、字号须为 12–72、宽度须为 240–1920，颜色须为 #RRGGBB")
	}
	return request, nil
}

// parseColor 转换已校验的 #RRGGBB 颜色
func parseColor(value string) color.RGBA {
	parsed, _ := strconv.ParseUint(value[1:], 16, 24)
	return color.RGBA{R: uint8(parsed >> 16), G: uint8(parsed >> 8), B: uint8(parsed), A: 0xFF}
}
