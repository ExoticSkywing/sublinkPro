package utils

import (
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	"github.com/robfig/cron/v3"
)

const splitMix64Increment = uint64(0x9e3779b97f4a7c15)

var standardCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// StaggerPeriodicCronExpr 对通用周期性 5 段 Cron 预设（min hour dom mon dow）
// 执行基于 namespace 与 id 的确定性 Jenkins-H 风格错峰相位改写，同时保留用户显式
// 指定的自定义墙钟时间表。
//
// 改写规则：
//   - "*/M * * * *" (2 <= M <= 59)       -> "<offset>-59/<M> * * * *"（M >= 4 且 offset == 0 时避开 :00）
//   - "0 * * * *"                        -> "<min> * * * *"（min 落在 2..58）
//   - "0 */H <dom> <mon> <dow>" (2..23)  -> 24%H == 0 时为 "<min> <hourOffset>-23/<H> <dom> <mon> <dow>"，
//     否则仅错峰分钟为 "<min> */<H> <dom> <mon> <dow>"
//   - "0 0 <dom> <mon> <dow>"            -> "<min> <hour> <dom> <mon> <dow>"（hour 落在 0..23，min 落在 2..58）
//
// 改写结果会使用标准 5 段 robfig/cron 解析器校验；若解析失败，则返回清理空白后的原始表达式。
func StaggerPeriodicCronExpr(namespace string, id int, cronExpr string) string {
	fields := strings.Fields(cronExpr)
	if len(fields) == 0 {
		return ""
	}
	cleaned := strings.Join(fields, " ")
	if len(fields) != 5 {
		return cleaned
	}

	minute, hour, dom, mon, dow := fields[0], fields[1], fields[2], fields[3], fields[4]
	hashMin, hashHour := cronStaggerHashes(namespace, id)
	staggeredMinute := 2 + int(hashMin%57) // 2..58

	var candidate string
	switch {
	case hour == "*" && dom == "*" && mon == "*" && dow == "*":
		if step, ok := parseCronWildcardStep(minute, 2, 59); ok {
			offset := int(hashMin % uint64(step))
			if step >= 4 && offset == 0 {
				offset = 1 + int(hashMin%uint64(step-1))
			}
			candidate = fmt.Sprintf("%d-59/%d * * * *", offset, step)
		} else if minute == "0" {
			candidate = fmt.Sprintf("%d * * * *", staggeredMinute)
		}
	case minute == "0" && hour == "0":
		staggeredHour := int(hashHour % 24)
		candidate = fmt.Sprintf("%d %d %s %s %s", staggeredMinute, staggeredHour, dom, mon, dow)
	case minute == "0":
		if step, ok := parseCronWildcardStep(hour, 2, 23); ok {
			if 24%step == 0 {
				hourOffset := int(hashHour % uint64(step))
				candidate = fmt.Sprintf("%d %d-23/%d %s %s %s", staggeredMinute, hourOffset, step, dom, mon, dow)
			} else {
				candidate = fmt.Sprintf("%d */%d %s %s %s", staggeredMinute, step, dom, mon, dow)
			}
		}
	}

	if candidate == "" {
		return cleaned
	}
	if _, err := standardCronParser.Parse(candidate); err != nil {
		return cleaned
	}
	return candidate
}

func cronStaggerHashes(namespace string, id int) (uint64, uint64) {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s:%d", namespace, id)
	seed := h.Sum64()
	return splitMix64(seed), splitMix64(seed + splitMix64Increment)
}

func splitMix64(x uint64) uint64 {
	x += splitMix64Increment
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func parseCronWildcardStep(field string, minVal, maxVal int) (int, bool) {
	raw, ok := strings.CutPrefix(field, "*/")
	if !ok || raw == "" {
		return 0, false
	}
	step, err := strconv.Atoi(raw)
	if err != nil || step < minVal || step > maxVal || strconv.Itoa(step) != raw {
		return 0, false
	}
	return step, true
}
