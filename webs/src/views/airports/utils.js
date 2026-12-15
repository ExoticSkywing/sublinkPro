// Counts describe passes, not whether a check has run. Keep support for older API responses.
export const getAirportTestState = (nodeStats, nodeCount) => {
  if (nodeCount === 0) return 'empty';
  const hasTestData = nodeStats && (nodeStats.hasTestedNodes || nodeStats.delayPassCount > 0 || nodeStats.speedPassCount > 0);
  return hasTestData ? 'tested' : 'untested';
};

export const parseAirportPriority = (value) => {
  const input = value.trim();
  if (input === '') return 0;
  if (!/^[+-]?\d+$/.test(input)) return null;

  const priority = Number(input);
  return priority >= -2147483648 && priority <= 2147483647 ? priority : null;
};

// Cron 表达式验证
export const validateCronExpression = (cron) => {
  if (!cron) return false;
  const parts = cron.trim().split(/\s+/);
  if (parts.length !== 5) return false;

  const ranges = [
    { min: 0, max: 59 }, // 分钟
    { min: 0, max: 23 }, // 小时
    { min: 1, max: 31 }, // 日
    { min: 1, max: 12 }, // 月
    { min: 0, max: 7 } // 星期 (0和7都表示周日)
  ];

  for (let i = 0; i < 5; i++) {
    const part = parts[i];
    const range = ranges[i];

    const segments = part.split(',');
    for (const segment of segments) {
      if (segment === '*') {
        continue;
      }

      const wildcardStepMatch = segment.match(/^\*\/(\d+)$/);
      if (wildcardStepMatch) {
        if (parseInt(wildcardStepMatch[1], 10) <= 0) {
          return false;
        }
        continue;
      }

      const stepMatch = segment.match(/^(\d+|\d+-\d+)\/(\d+)$/);
      if (stepMatch) {
        const step = parseInt(stepMatch[2], 10);
        if (step <= 0) {
          return false;
        }

        const [startRaw, endRaw] = stepMatch[1].split('-');
        const start = parseInt(startRaw, 10);
        const end = endRaw ? parseInt(endRaw, 10) : start;
        if (start > end) {
          return false;
        }
        if (start < range.min || end > range.max) {
          return false;
        }
        continue;
      }

      const rangeMatch = segment.match(/^(\d+)-(\d+)$/);
      if (rangeMatch) {
        const start = parseInt(rangeMatch[1], 10);
        const end = parseInt(rangeMatch[2], 10);
        if (start > end || start < range.min || end > range.max) {
          return false;
        }
        continue;
      }

      if (/^\d+$/.test(segment)) {
        const value = parseInt(segment, 10);
        if (value < range.min || value > range.max) {
          return false;
        }
        continue;
      }

      return false;
    }
  }
  return true;
};

// 格式化日期时间
export const formatDateTime = (dateTimeString) => {
  if (!dateTimeString || dateTimeString === '0001-01-01T00:00:00Z') {
    return '-';
  }
  try {
    const date = new Date(dateTimeString);
    if (isNaN(date.getTime())) {
      return '-';
    }
    const year = date.getFullYear();
    const month = String(date.getMonth() + 1).padStart(2, '0');
    const day = String(date.getDate()).padStart(2, '0');
    const hours = String(date.getHours()).padStart(2, '0');
    const minutes = String(date.getMinutes()).padStart(2, '0');
    const seconds = String(date.getSeconds()).padStart(2, '0');
    return `${year}-${month}-${day} ${hours}:${minutes}:${seconds}`;
  } catch {
    return '-';
  }
};

// 真实主流客户端 User-Agent 预设（均支持拉取 Mihomo/Clash 全协议 YAML 或全协议 Base64 订阅及流量头）
export const USER_AGENT_OPTIONS = [
  {
    id: 'default',
    labelKey: 'airports.form.userAgentOptions.none',
    descKey: 'airports.form.userAgentOptions.noneDesc',
    value: ''
  },
  {
    id: 'clash_verge',
    labelKey: 'airports.form.userAgentOptions.clashVerge',
    descKey: 'airports.form.userAgentOptions.clashVergeDesc',
    value: 'clash-verge/v2.2.3',
    recommended: true,
    quickKey: 'airports.form.userAgentOptions.quick.clashVerge'
  },
  {
    id: 'flclash',
    labelKey: 'airports.form.userAgentOptions.flclash',
    descKey: 'airports.form.userAgentOptions.flclashDesc',
    value: 'FlClash/v0.8.86 clash.meta',
    quickKey: 'airports.form.userAgentOptions.quick.flclash'
  },
  {
    id: 'mihomo_party',
    labelKey: 'airports.form.userAgentOptions.mihomoParty',
    descKey: 'airports.form.userAgentOptions.mihomoPartyDesc',
    value: 'mihomo.party/v1.7.6 (clash.meta)',
    quickKey: 'airports.form.userAgentOptions.quick.mihomoParty'
  },
  {
    id: 'cmfa',
    labelKey: 'airports.form.userAgentOptions.cmfa',
    descKey: 'airports.form.userAgentOptions.cmfaDesc',
    value: 'ClashMetaForAndroid/2.11.5.Meta',
    quickKey: 'airports.form.userAgentOptions.quick.cmfa'
  },
  {
    id: 'stash',
    labelKey: 'airports.form.userAgentOptions.stash',
    descKey: 'airports.form.userAgentOptions.stashDesc',
    value: 'Stash/3.0.0 Clash/1.18.0',
    quickKey: 'airports.form.userAgentOptions.quick.stash'
  },
  {
    id: 'shadowrocket',
    labelKey: 'airports.form.userAgentOptions.shadowrocket',
    descKey: 'airports.form.userAgentOptions.shadowrocketDesc',
    value: 'Shadowrocket/2556 CFNetwork/3826.400.120 Darwin/24.3.0',
    quickKey: 'airports.form.userAgentOptions.quick.shadowrocket'
  },
  {
    id: 'v2rayn',
    labelKey: 'airports.form.userAgentOptions.v2rayn',
    descKey: 'airports.form.userAgentOptions.v2raynDesc',
    value: 'v2rayN/7.10.5',
    quickKey: 'airports.form.userAgentOptions.quick.v2rayn'
  },
  {
    id: 'mihomo',
    labelKey: 'airports.form.userAgentOptions.mihomo',
    descKey: 'airports.form.userAgentOptions.mihomoDesc',
    value: 'mihomo/1.19.10'
  },
  {
    id: 'clash_meta',
    labelKey: 'airports.form.userAgentOptions.clashMeta',
    descKey: 'airports.form.userAgentOptions.clashMetaDesc',
    value: 'clash.meta'
  }
];

export const QUICK_USER_AGENT_OPTIONS = USER_AGENT_OPTIONS.filter((item) => Boolean(item.quickKey));

// 内置国内家宽出口隧道代理地址（由同内网 cn-exit-proxy 经 Tailscale 转发至国内 Android KSU 网关物理 wlan0 直出）
export const CN_DOMESTIC_PROXY_LINK = 'socks5://cn-exit-proxy:18661';

export const PROXY_DOWNLOAD_PRESETS = [
  {
    id: 'cn_home',
    labelKey: 'airports.form.proxyDownload.presets.cnHomeChip',
    optionNameKey: 'airports.form.proxyDownload.presets.cnHomeOptionName',
    groupKey: 'airports.form.proxyDownload.presets.cnHomeGroup',
    value: CN_DOMESTIC_PROXY_LINK,
    domestic: true
  },
  {
    id: 'auto_best',
    labelKey: 'airports.form.proxyDownload.presets.autoBestChip',
    value: ''
  }
];

// 当输入框等于当前已选值或精确命中某个预设值时展开完整预设列表，避免切换预设时必须先清空输入框
export const filterUserAgentOptions = (options, inputValue, currentValue = '', translateText = (k) => k) => {
  const query = `${inputValue ?? ''}`.trim();
  const current = `${currentValue ?? ''}`.trim();
  if (!query || query === current || options.some((opt) => opt.value === query)) {
    return options;
  }
  const lower = query.toLowerCase();
  return options.filter((opt) => {
    const label = opt.labelKey ? `${translateText(opt.labelKey)}` : `${opt.label ?? ''}`;
    const desc = opt.descKey ? `${translateText(opt.descKey)}` : `${opt.desc ?? ''}`;
    return (
      `${opt.value ?? ''}`.toLowerCase().includes(lower) ||
      label.toLowerCase().includes(lower) ||
      desc.toLowerCase().includes(lower)
    );
  });
};

// 格式化字节为人类可读格式
export const formatBytes = (bytes, decimals = 2) => {
  if (!bytes || bytes === 0) return '0 B';
  const k = 1024;
  const sizes = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  const i = Math.floor(Math.log(Math.abs(bytes)) / Math.log(k));
  return parseFloat((bytes / Math.pow(k, i)).toFixed(decimals)) + ' ' + sizes[Math.min(i, sizes.length - 1)];
};

// 格式化过期时间 - 直接显示日期
export const formatExpireTime = (timestamp) => {
  if (!timestamp || timestamp === 0) return '';

  const expireDate = new Date(timestamp * 1000);
  const now = new Date();
  const year = expireDate.getFullYear();
  const month = String(expireDate.getMonth() + 1).padStart(2, '0');
  const day = String(expireDate.getDate()).padStart(2, '0');
  const hours = String(expireDate.getHours()).padStart(2, '0');
  const minutes = String(expireDate.getMinutes()).padStart(2, '0');
  const seconds = String(expireDate.getSeconds()).padStart(2, '0');
  const dateStr = `${year}-${month}-${day} ${hours}:${minutes}:${seconds}`;

  // 判断是否已过期
  if (expireDate < now) {
    return `${dateStr} (已过期)`;
  }
  return dateStr;
};

// 根据使用率百分比返回颜色
export const getUsageColor = (percent) => {
  if (percent < 60) return '#22c55e';
  if (percent < 85) return '#f59e0b';
  return '#ef4444';
};
