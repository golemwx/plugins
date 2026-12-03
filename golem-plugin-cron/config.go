package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
)

const (
	maxJobNameLength = 64        // 计划名长度上限
	maxParamsBytes   = 200 << 10 // 单个计划参数大小上限
	maxJobs          = 32        // 计划数量上限
	maxTargets       = 16        // 单个计划目标数量上限
)

const defaultTimezone = "Asia/Shanghai" // 默认计划时区

// cronParser 只接受五字段表达式和 @descriptor，不开启秒字段
var cronParser = cron.NewParser(
	cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor,
)

// Job 保存一个定时调用及其结果投递目标
type Job struct {
	Name       string   `toml:"name" validate:"required,min=1,max=64"`                          // 计划名称
	Schedule   string   `toml:"schedule" validate:"required,cron"`                              // 五字段 Cron 表达式或 @descriptor
	Capability string   `toml:"capability" validate:"required,max=128"`                         // 要调用的跨插件能力名
	Params     string   `toml:"params"`                                                         // 能力请求的 JSON 对象参数
	Targets    []string `toml:"targets" validate:"required,min=1,max=16,dive,required,max=256"` // 结果投递目标选择器
}

// Config 保存时区和定时计划
type Config struct {
	Timezone string `toml:"timezone" validate:"required,max=64"` // 计划触发时区
	Jobs     []Job  `toml:"jobs" validate:"max=32,dive"`         // 定时计划列表
}

// DefaultConfig 返回默认业务配置
func DefaultConfig() Config {
	return Config{Timezone: defaultTimezone, Jobs: []Job{}}
}

// Validate 校验时区、计划唯一性、表达式与请求参数
func (config *Config) Validate() error {
	if config == nil {
		return errors.New("定时任务配置不能为空")
	}
	if _, err := time.LoadLocation(config.Timezone); err != nil {
		return fmt.Errorf("时区 %q 无效", config.Timezone)
	}
	if len(config.Jobs) > maxJobs {
		return fmt.Errorf("计划数量不能超过 %d", maxJobs)
	}

	seen := make(map[string]struct{}, len(config.Jobs))
	for _, job := range config.Jobs {
		if err := validateJobName(job.Name); err != nil {
			return err
		}
		if _, exists := seen[job.Name]; exists {
			return fmt.Errorf("计划 %q 重复", job.Name)
		}
		seen[job.Name] = struct{}{}
		if _, err := cronParser.Parse(job.Schedule); err != nil {
			return fmt.Errorf("计划 %q 的 Cron 表达式无效", job.Name)
		}
		if len(job.Targets) == 0 || len(job.Targets) > maxTargets {
			return fmt.Errorf("计划 %q 的目标数量必须在 1 到 %d 之间", job.Name, maxTargets)
		}
		for _, target := range job.Targets {
			if strings.TrimSpace(target) == "" || len(target) > 256 {
				return fmt.Errorf("计划 %q 包含无效目标", job.Name)
			}
		}
		if params := strings.TrimSpace(job.Params); params != "" {
			var object map[string]json.RawMessage
			if err := json.Unmarshal([]byte(params), &object); err != nil || object == nil {
				return fmt.Errorf("计划 %q 的参数必须是 JSON 对象", job.Name)
			}
			if len(params) > maxParamsBytes {
				return fmt.Errorf("计划 %q 的参数不能超过 %d 字节", job.Name, maxParamsBytes)
			}
		}
	}
	return nil
}

// validateJobName 限制计划名只包含字母、数字、下划线和连字符
func validateJobName(name string) error {
	if name == "" || len(name) > maxJobNameLength {
		return fmt.Errorf("计划名长度必须在 1 到 %d 个字符之间", maxJobNameLength)
	}
	for _, character := range name {
		if character != '_' && character != '-' &&
			(character < '0' || character > '9') &&
			(character < 'a' || character > 'z') &&
			(character < 'A' || character > 'Z') {
			return fmt.Errorf("计划名 %q 只能包含字母、数字、下划线和连字符", name)
		}
	}
	return nil
}
