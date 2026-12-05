package route

import (
	"fmt"
	"net"
	"strings"
)

// 置信度。判定只依据“路径上出现了哪些骨干网的地址、出现的先后顺序”，并且每个结论都附带证据（哪一跳、哪个 IP、属于哪个 ASN）。
const (
	Sure    = "sure"    // 确定：有明确的骨干网证据，且没有互相矛盾的证据
	Mixed   = "mixed"   // 混合：同时出现多种骨干网，或顺序不典型，结论只是倾向
	Unknown = "unknown" // 无法确定：没有可识别的骨干网地址，或探测不完整
)

// Verdict 是对一条路径的线路判定。
type Verdict struct {
	Code       string   `json:"code"`       // cn2_gia / cn2_gt / ctg / as9929 / as4837 / cug / mix_4837_9929 / cmin2 / cmi / cmnet / as4134 / mixed / unknown
	Label      string   `json:"label"`      // 给人看的名称
	Confidence string   `json:"confidence"` // sure / mixed / unknown
	Evidence   []string `json:"evidence"`   // 每条一行，如“第 7 跳 59.43.x.x → AS4809 (CN2)”
	ASPath     []int    `json:"as_path"`    // 路径上依次出现的已识别 ASN（相邻去重）
	Reached    bool     `json:"reached"`
}

type seen struct {
	ttl   int
	ip    string
	asn   int
	cn2   bool // 命中 59.43.0.0/16（CN2 骨干内部段）
	bb163 bool // 命中 202.97.0.0/16（电信 163 核心骨干，区别于普通省网接入）
	bb169 bool // 命中 219.158.0.0/16（联通 169 核心骨干，区别于普通省网接入）
}

func carrierOfASN(asn int) string {
	switch asn {
	case 4134, 4809, 23764, 4812:
		return "telecom"
	case 4837, 9929, 10099, 4808, 17621, 17623:
		return "unicom"
	case 9808, 58453, 58807, 56040, 24400:
		return "mobile"
	}
	return ""
}

func carrierLabel(c string) string {
	switch c {
	case "telecom":
		return "电信"
	case "unicom":
		return "联通"
	case "mobile":
		return "移动"
	}
	return c
}

// Classify 判定一条路径。
// 结合方向语义（tr.ID == "outbound" 为去程，其余非空 ID 视为回程）、目标运营商以及核心骨干段
// （59.43 / 202.97 / 219.158）粒度，避免省网接入或三网精品线路末段跨网投递造成误判。
// 同一份 Trace 在不同前缀表版本下可能得到不同结论，调用方可记录 PrefixTable.Version。
func Classify(t *PrefixTable, tr Trace) Verdict {
	v := Verdict{Reached: tr.Reached}
	var hs []seen
	for _, h := range tr.Hops {
		ip := net.ParseIP(h.IP)
		if ip == nil || !IsPublic(ip) || h.IP == tr.Target { // 目标自己的地址不算“路径证据”
			continue
		}
		s := seen{
			ttl:   h.TTL,
			ip:    h.IP,
			asn:   t.ASN(ip),
			cn2:   Is59_43(ip),
			bb163: Is202_97(ip),
			bb169: Is219_158(ip),
		}
		if s.cn2 {
			s.asn = 4809
		}
		if s.asn != 0 {
			hs = append(hs, s)
			if n := len(v.ASPath); n == 0 || v.ASPath[n-1] != s.asn {
				v.ASPath = append(v.ASPath, s.asn)
			}
		}
	}

	isReturn := tr.ID != "" && tr.ID != "outbound"
	dstCarrier := TargetCarrier(tr.ID)

	name := func(asn int) string {
		if n, ok := t.Names[asn]; ok {
			return n
		}
		return "AS" + fmt.Sprint(asn)
	}
	ev := func(s seen) string {
		extra := ""
		switch {
		case s.cn2:
			extra = "（59.43.0.0/16，CN2 骨干内部地址）"
		case s.bb163:
			extra = "（202.97.0.0/16，163 核心骨干）"
		case s.bb169:
			extra = "（219.158.0.0/16，169 核心骨干）"
		}
		return fmt.Sprintf("第 %d 跳 %s → AS%d %s%s", s.ttl, s.ip, s.asn, name(s.asn), extra)
	}
	pick := func(match func(seen) bool, max int) (out []seen) {
		for _, s := range hs {
			if match(s) {
				out = append(out, s)
				if len(out) == max {
					break
				}
			}
		}
		return
	}
	add := func(ss []seen) {
		for _, s := range ss {
			v.Evidence = append(v.Evidence, ev(s))
		}
	}
	has := func(asn int) bool { return len(pick(func(s seen) bool { return s.asn == asn }, 1)) > 0 }
	first := func(match func(seen) bool) int {
		for i, s := range hs {
			if match(s) {
				return i
			}
		}
		return -1
	}
	set := func(code, label, conf string) Verdict { v.Code, v.Label, v.Confidence = code, label, conf; return v }

	// splitOtherBackbones 检查除主干运营商以外的竞争骨干（4809/202.97/4837/9929/58807/58453/23764）。
	// 在明确回程且已知目标运营商时，出现在主干之后的“目标所属运营商国内落地段”属于正常跨网投递，
	// 归入 handoff；其余归入 conflict。
	splitOtherBackbones := func(primaryIdx int, primaryCarrier string, isOther func(seen) bool) (conflict, handoff []seen) {
		for i, s := range hs {
			if !isOther(s) {
				continue
			}
			c := carrierOfASN(s.asn)
			if isReturn && dstCarrier != "" && dstCarrier != primaryCarrier && c == dstCarrier && i > primaryIdx {
				handoff = append(handoff, s)
				continue
			}
			conflict = append(conflict, s)
		}
		return
	}

	addHandoff := func(handoff []seen) {
		if len(handoff) == 0 {
			return
		}
		s := handoff[0]
		v.Evidence = append(v.Evidence, fmt.Sprintf("第 %d 跳 %s → AS%d %s（国内互联转交目标%s网络）", s.ttl, s.ip, s.asn, name(s.asn), carrierLabel(dstCarrier)))
	}

	cn2, ctg := has(4809), has(23764)
	n4134, bb163 := has(4134), len(pick(func(s seen) bool { return s.bb163 }, 1)) > 0
	n4837, bb169 := has(4837), len(pick(func(s seen) bool { return s.bb169 }, 1)) > 0
	n9929, cug := has(9929), has(10099)
	cmin2, cmi := has(58807), has(58453)

	incomplete := len(tr.Hops) < 3 || (!tr.Reached && len(hs) == 0)

	switch {
	// 电信：CN2（AS4809 / 59.43.0.0/16）
	case cn2:
		add(pick(func(s seen) bool { return s.asn == 4809 }, 3))
		fc := first(func(s seen) bool { return s.asn == 4809 })
		conflict, handoff := splitOtherBackbones(fc, "telecom", func(s seen) bool {
			return s.asn == 4837 || s.asn == 9929 || s.asn == 58807 || s.asn == 58453
		})
		if len(conflict) > 0 {
			if len(conflict) > 2 {
				conflict = conflict[:2]
			}
			add(conflict)
			return set("mixed", "混合：同时出现 CN2 与其他运营商骨干", Mixed)
		}
		if bb163 {
			f163 := first(func(s seen) bool { return s.bb163 })
			add(pick(func(s seen) bool { return s.bb163 }, 1))
			if isReturn {
				// 回程（海外→国内）经 59.43 入国门后再走 202.97 骨干是典型半程 CN2（CN2 GT）
				if f163 > fc {
					return set("cn2_gt", "电信 CN2 GT（回程经 163 骨干）", Sure)
				}
				return set("cn2_gt", "电信 CN2 GT", Sure)
			}
			if f163 < fc {
				// 去程先走 163 核心骨干（202.97）再进 CN2：典型的 CN2 GT
				return set("cn2_gt", "电信 CN2 GT", Sure)
			}
			// 去程进 CN2 之后才出现 202.97：保守按 GIA 降为混合
			return set("cn2_gia", "电信 CN2 GIA（末段混有 163 骨干）", Mixed)
		}
		if n4134 {
			// 仅有普通 AS4134 省网/城域接入段，未走 202.97 163 核心骨干：属于纯 CN2 GIA 正常接入
			s := pick(func(s seen) bool { return s.asn == 4134 }, 1)[0]
			v.Evidence = append(v.Evidence, fmt.Sprintf("第 %d 跳 %s → AS4134 %s（省网/城域接入，未见 202.97 骨干）", s.ttl, s.ip, name(4134)))
		}
		addHandoff(handoff)
		return set("cn2_gia", "电信 CN2 GIA", Sure)

	// 联通：AS9929（A 网 / CUG 精品）
	case n9929:
		add(pick(func(s seen) bool { return s.asn == 9929 }, 3))
		f9 := first(func(s seen) bool { return s.asn == 9929 })
		conflict, handoff := splitOtherBackbones(f9, "unicom", func(s seen) bool {
			return s.asn == 4809 || s.bb163 || s.asn == 58807 || s.asn == 58453 || s.asn == 23764
		})
		if len(conflict) > 0 {
			if len(conflict) > 2 {
				conflict = conflict[:2]
			}
			add(conflict)
			return set("mixed", "混合：同时出现联通 9929 与其他运营商骨干", Mixed)
		}
		if cug {
			add(pick(func(s seen) bool { return s.asn == 10099 }, 1))
		}
		if bb169 {
			add(pick(func(s seen) bool { return s.bb169 }, 2))
			return set("mix_4837_9929", "联通 9929（A 网）与 4837 混合", Mixed)
		}
		if n4837 {
			// 仅有普通 AS4837 省网/城域接入段，未见 219.158 核心骨干
			s := pick(func(s seen) bool { return s.asn == 4837 }, 1)[0]
			v.Evidence = append(v.Evidence, fmt.Sprintf("第 %d 跳 %s → AS4837 %s（省网/城域接入，未见 219.158 骨干）", s.ttl, s.ip, name(4837)))
		}
		addHandoff(handoff)
		return set("as9929", "联通 AS9929（A 网 / CUG 精品）", Sure)

	// 移动：CMIN2（AS58807 精品）
	case cmin2:
		add(pick(func(s seen) bool { return s.asn == 58807 }, 3))
		fm := first(func(s seen) bool { return s.asn == 58807 })
		conflict, handoff := splitOtherBackbones(fm, "mobile", func(s seen) bool {
			return s.asn == 4809 || s.bb163 || s.bb169 || s.asn == 9929 || s.asn == 23764
		})
		if len(conflict) > 0 {
			if len(conflict) > 2 {
				conflict = conflict[:2]
			}
			add(conflict)
			return set("mixed", "混合：同时出现移动 CMIN2 与其他运营商骨干", Mixed)
		}
		addHandoff(handoff)
		return set("cmin2", "移动 CMIN2（AS58807 精品）", Sure)

	// 电信：CTGNet（AS23764 国际精品，未落入 CN2 时独立识别）
	case ctg:
		add(pick(func(s seen) bool { return s.asn == 23764 }, 3))
		fc := first(func(s seen) bool { return s.asn == 23764 })
		conflict, handoff := splitOtherBackbones(fc, "telecom", func(s seen) bool {
			return s.bb169 || s.asn == 9929 || s.asn == 58807 || s.asn == 58453
		})
		if len(conflict) > 0 {
			if len(conflict) > 2 {
				conflict = conflict[:2]
			}
			add(conflict)
			return set("mixed", "混合：同时出现电信 CTGNet 与其他运营商骨干", Mixed)
		}
		if bb163 {
			add(pick(func(s seen) bool { return s.bb163 }, 1))
			return set("ctg", "电信 CTGNet（AS23764，经 163 骨干）", Mixed)
		}
		addHandoff(handoff)
		return set("ctg", "电信 CTGNet（AS23764 精品）", Sure)

	// 移动：CMI（AS58453 国际）
	case cmi:
		add(pick(func(s seen) bool { return s.asn == 58453 }, 3))
		fm := first(func(s seen) bool { return s.asn == 58453 })
		conflict, handoff := splitOtherBackbones(fm, "mobile", func(s seen) bool {
			return s.asn == 4809 || s.bb163 || s.bb169 || s.asn == 9929 || s.asn == 23764
		})
		if len(conflict) > 0 {
			if len(conflict) > 2 {
				conflict = conflict[:2]
			}
			add(conflict)
			return set("mixed", "混合：同时出现移动 CMI 与其他运营商骨干", Mixed)
		}
		if has(9808) {
			add(pick(func(s seen) bool { return s.asn == 9808 }, 1))
		}
		addHandoff(handoff)
		return set("cmi", "移动 CMI（AS58453 国际）", Sure)

	case has(9808) && !n4837 && !n4134:
		add(pick(func(s seen) bool { return s.asn == 9808 }, 3))
		return set("cmnet", "移动 CMNET 骨干（AS9808）", Sure)

	case n4837 && !n4134:
		if cug {
			add(pick(func(s seen) bool { return s.asn == 10099 }, 1))
		}
		add(pick(func(s seen) bool { return s.asn == 4837 }, 3))
		return set("as4837", "联通 AS4837（169 骨干，普通线路）", Sure)

	case n4134 && !n4837:
		add(pick(func(s seen) bool { return s.asn == 4134 }, 3))
		return set("as4134", "电信 AS4134（163 骨干，普通线路）", Sure)

	case n4134 && n4837:
		// 回程测跨网目标时，若先出现对方主干、后出现目标运营商（如三网 4837 测电信目标），按跨境主干判
		f4134 := first(func(s seen) bool { return s.asn == 4134 })
		f4837 := first(func(s seen) bool { return s.asn == 4837 })
		if isReturn && dstCarrier == "telecom" && f4837 < f4134 && !bb163 {
			add(pick(func(s seen) bool { return s.asn == 4837 }, 3))
			addHandoff(pick(func(s seen) bool { return s.asn == 4134 }, 1))
			return set("as4837", "联通 AS4837（169 骨干，普通线路）", Sure)
		}
		if isReturn && dstCarrier == "unicom" && f4134 < f4837 && !bb169 {
			add(pick(func(s seen) bool { return s.asn == 4134 }, 3))
			addHandoff(pick(func(s seen) bool { return s.asn == 4837 }, 1))
			return set("as4134", "电信 AS4134（163 骨干，普通线路）", Sure)
		}
		add(pick(func(s seen) bool { return s.asn == 4134 || s.asn == 4837 }, 3))
		return set("mixed", "混合：电信 163 与联通 169 骨干都出现", Mixed)

	case cug:
		add(pick(func(s seen) bool { return s.asn == 10099 }, 3))
		return set("cug", "联通 CUG 国际（AS10099）", Sure)

	case len(hs) > 0:
		add(hs[:1])
		return set("unknown", "只识别到局部地址，无法确定线路", Unknown)
	}
	if incomplete {
		v.Evidence = []string{"探测不完整：回应的跳太少或没有到达目标，不下结论"}
	} else {
		v.Evidence = []string{"路径中没有可识别的骨干网地址（可能 ICMP 被屏蔽、或走的是本表未收录的网络）"}
	}
	return set("unknown", "无法确定", Unknown)
}

// ConfLabel 返回置信度的中文名。
func ConfLabel(c string) string {
	switch c {
	case Sure:
		return "确定"
	case Mixed:
		return "混合"
	}
	return "无法确定"
}

// Summary 把多条路径的判定合成一句话，用于顶部概览。
func Summary(vs map[string]Verdict) string {
	cnt := map[string]int{}
	for _, v := range vs {
		cnt[v.Label]++
	}
	var parts []string
	for l, n := range cnt {
		parts = append(parts, fmt.Sprintf("%s ×%d", l, n))
	}
	sortStrings(parts)
	return strings.Join(parts, "；")
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}
