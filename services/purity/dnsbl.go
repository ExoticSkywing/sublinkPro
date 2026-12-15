package purity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sublink/models"
	"sync"
	"time"
)

const (
	defaultCloudflareDoHURL = "https://cloudflare-dns.com/dns-query"
	defaultGoogleDoHURL     = "https://dns.google/resolve"
	dnsblPerQueryTimeout    = 2500 * time.Millisecond
)

type dnsblZoneDef struct {
	ID         string
	Name       string
	Zone       string
	Kind       string // "mail" | "abuse" | "tor"
	Ignore     []string
	ProxyCodes []int
}

var defaultDNSBLZones = []dnsblZoneDef{
	{ID: "spamcop", Name: "SpamCop", Zone: "bl.spamcop.net", Kind: "mail"},
	{ID: "barracuda", Name: "Barracuda", Zone: "b.barracudacentral.org", Kind: "mail"},
	{ID: "psbl", Name: "PSBL", Zone: "psbl.surriel.com", Kind: "mail"},
	{ID: "mailspike", Name: "Mailspike", Zone: "z.mailspike.net", Kind: "mail"},
	{ID: "uceprotect", Name: "UCEPROTECT L1", Zone: "dnsbl-1.uceprotect.net", Kind: "mail"},
	{ID: "gbudb", Name: "GBUdb", Zone: "truncate.gbudb.net", Kind: "mail"},
	{ID: "backscatterer", Name: "Backscatterer", Zone: "ips.backscatterer.org", Kind: "mail"},
	{ID: "lashback", Name: "LashBack UBL", Zone: "ubl.unsubscore.com", Kind: "mail"},
	{ID: "sorbs", Name: "SORBS", Zone: "dnsbl.sorbs.net", Kind: "mail"},
	{ID: "interserver", Name: "InterServer", Zone: "rbl.interserver.net", Kind: "abuse"},
	{ID: "blocklistde", Name: "blocklist.de", Zone: "bl.blocklist.de", Kind: "abuse"},
	{ID: "s5h", Name: "S5H", Zone: "all.s5h.net", Kind: "abuse"},
	{ID: "dronebl", Name: "DroneBL", Zone: "dnsbl.dronebl.org", Kind: "abuse", ProxyCodes: []int{8, 9, 10, 11, 14, 19}},
	{ID: "dantor", Name: "dan.me.uk Tor", Zone: "tor.dan.me.uk", Kind: "tor"},
}

// isValidDNSBLAnswer 严格校验 DNSBL 返回 IP：仅接受 127.0.0.2~127.0.0.20（Tor 专用区额外允许官方 127.0.0.100），
// 彻底过滤 127.0.0.1、127.0.0.254/255 与 127.255.* 等公共 DoH 拒绝/限流错误码。
func isValidDNSBLAnswer(z dnsblZoneDef, ans string) bool {
	parsed := net.ParseIP(strings.TrimSpace(ans))
	if parsed == nil {
		return false
	}
	ip4 := parsed.To4()
	if ip4 == nil || ip4[0] != 127 || ip4[1] != 0 || ip4[2] != 0 {
		return false
	}
	if z.Kind == "tor" && ip4[3] == 100 {
		return true
	}
	return ip4[3] >= 2 && ip4[3] <= 20
}

// QueryDNSBL 并发通过 Cloudflare / Google DoH JSON 接口查询 14 路公开 DNSBL（单路 2.5s 超时）。
func (c *Client) QueryDNSBL(ctx context.Context, ipStr string) *models.PurityDNSBLInput {
	if !c.allowV2External() {
		return nil
	}
	parsed := net.ParseIP(strings.TrimSpace(ipStr))
	if parsed == nil {
		return nil
	}
	ip4 := parsed.To4()
	if ip4 == nil {
		// 仅 IPv4 支持标准 DNSBL 反转字节序反查
		return nil
	}
	reversed := fmt.Sprintf("%d.%d.%d.%d", ip4[3], ip4[2], ip4[1], ip4[0])

	if ctx == nil {
		ctx = context.Background()
	}
	httpClient, cleanup := c.newV2HTTPClient(dnsblPerQueryTimeout)
	defer cleanup()

	resolvers := make([]string, 0, 2)
	cfURL := strings.TrimSpace(c.dohPrimaryURL)
	if cfURL == "" {
		cfURL = defaultCloudflareDoHURL
	}
	resolvers = append(resolvers, cfURL)
	gURL := strings.TrimSpace(c.dohFallbackURL)
	if gURL == "" {
		gURL = defaultGoogleDoHURL
	}
	if gURL != cfURL {
		resolvers = append(resolvers, gURL)
	}

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = &models.PurityDNSBLInput{
			Hits: make([]string, 0),
		}
	)

	for _, zone := range defaultDNSBLZones {
		wg.Add(1)
		go func(z dnsblZoneDef) {
			defer wg.Done()
			qname := reversed + "." + z.Zone
			answers, ok := resolveDoHA(ctx, httpClient, resolvers, qname)
			if !ok {
				return
			}

			listed := false
			proxyHit := false
			for _, ans := range answers {
				if !isValidDNSBLAnswer(z, ans) {
					continue
				}
				ignored := false
				for _, ig := range z.Ignore {
					if ans == ig {
						ignored = true
						break
					}
				}
				if ignored {
					continue
				}
				listed = true
				if len(z.ProxyCodes) > 0 {
					parts := strings.Split(ans, ".")
					if len(parts) == 4 {
						if lastOctet, err := strconv.Atoi(parts[3]); err == nil {
							for _, code := range z.ProxyCodes {
								if lastOctet == code {
									proxyHit = true
									break
								}
							}
						}
					}
				}
			}

			mu.Lock()
			out.Checked++
			if listed {
				out.Hits = append(out.Hits, z.Name)
				switch z.Kind {
				case "mail":
					out.MailHits++
				case "abuse":
					out.AbuseHits++
				case "tor":
					out.TorHit = true
				}
				if proxyHit {
					out.ProxyCodeHit = true
				}
			}
			mu.Unlock()
		}(zone)
	}
	wg.Wait()

	if out.Checked == 0 {
		return nil
	}
	sort.Strings(out.Hits)
	return out
}

func resolveDoHA(ctx context.Context, client *http.Client, resolvers []string, qname string) ([]string, bool) {
	for _, base := range resolvers {
		if ctx.Err() != nil {
			return nil, false
		}
		reqCtx, cancel := context.WithTimeout(ctx, dnsblPerQueryTimeout)
		endpoint := fmt.Sprintf("%s?name=%s&type=A", base, url.QueryEscape(qname))
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Accept", "application/dns-json")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		cancel()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			continue
		}

		var doh struct {
			Status int `json:"Status"`
			Answer []struct {
				Type int    `json:"type"`
				Data string `json:"data"`
			} `json:"Answer"`
		}
		if err := json.Unmarshal(body, &doh); err != nil {
			continue
		}
		if doh.Status == 3 {
			// NXDOMAIN: 明确未上榜
			return nil, true
		}
		if doh.Status != 0 {
			// SERVFAIL / REFUSED: 切换下一个 DoH 解析器
			continue
		}
		answers := make([]string, 0, len(doh.Answer))
		for _, a := range doh.Answer {
			if a.Type == 1 && strings.TrimSpace(a.Data) != "" {
				answers = append(answers, strings.TrimSpace(a.Data))
			}
		}
		return answers, true
	}
	return nil, false
}
