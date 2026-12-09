export const DEFAULT_BARE_UAS = ['clash.meta', 'go-http-client/', 'python-requests/', 'curl/', 'wget/'];

export function formatBareUAs(value) {
  if (Array.isArray(value)) {
    return value
      .map((item) => String(item || '').trim())
      .filter(Boolean)
      .join(', ');
  }
  return String(value || '').trim();
}

export function parseIpEntries(ipList) {
  return String(ipList || '')
    .split(/[\n\r,;，]+/)
    .map((item) => item.trim())
    .filter(Boolean);
}

function parseIpv4ToInt(ip) {
  const parts = String(ip || '')
    .trim()
    .split('.');
  if (parts.length !== 4) return null;
  let value = 0;
  for (let i = 0; i < 4; i += 1) {
    if (!/^\d+$/.test(parts[i])) return null;
    const octet = Number(parts[i]);
    if (octet < 0 || octet > 255) return null;
    value = (value << 8) | octet;
  }
  return value >>> 0;
}

function stripIpv4MappedPrefix(ip) {
  const clean = String(ip || '')
    .trim()
    .toLowerCase();
  if (clean.startsWith('::ffff:')) {
    const tail = clean.slice(7);
    if (parseIpv4ToInt(tail) !== null) return tail;
  }
  return clean;
}

function parseIpv6ToHextets(ip) {
  const clean = String(ip || '')
    .trim()
    .toLowerCase();
  if (!clean.includes(':')) return null;

  const doubleColonParts = clean.split('::');
  if (doubleColonParts.length > 2) return null;

  const parseSide = (side) => {
    if (!side) return [];
    const tokens = side.split(':');
    const out = [];
    for (let i = 0; i < tokens.length; i += 1) {
      const token = tokens[i];
      if (token.includes('.') && i === tokens.length - 1) {
        const ipv4 = parseIpv4ToInt(token);
        if (ipv4 === null) return null;
        out.push((ipv4 >>> 16) & 0xffff, ipv4 & 0xffff);
      } else {
        if (!/^[0-9a-f]{1,4}$/.test(token)) return null;
        out.push(parseInt(token, 16));
      }
    }
    return out;
  };

  const left = parseSide(doubleColonParts[0]);
  if (left === null) return null;
  if (doubleColonParts.length === 1) {
    return left.length === 8 ? left : null;
  }

  const right = parseSide(doubleColonParts[1]);
  if (right === null) return null;
  const missing = 8 - (left.length + right.length);
  if (missing < 0) return null;

  return [...left, ...Array(missing).fill(0), ...right];
}

function ipv6MatchesPrefix(ipHextets, baseHextets, prefix) {
  if (!ipHextets || !baseHextets || !Number.isInteger(prefix) || prefix < 0 || prefix > 128) return false;
  let remaining = prefix;
  for (let i = 0; i < 8 && remaining > 0; i += 1) {
    if (remaining >= 16) {
      if (ipHextets[i] !== baseHextets[i]) return false;
      remaining -= 16;
    } else {
      const mask = (0xffff << (16 - remaining)) & 0xffff;
      if ((ipHextets[i] & mask) !== (baseHextets[i] & mask)) return false;
      remaining = 0;
    }
  }
  return true;
}

export function ipMatchesEntry(ip, entry) {
  const cleanIp = stripIpv4MappedPrefix(ip);
  const cleanEntry = stripIpv4MappedPrefix(entry);
  if (!cleanIp || !cleanEntry) return false;
  if (cleanIp === cleanEntry) return true;

  if (cleanEntry.includes('/')) {
    const [baseRaw, prefixRaw] = cleanEntry.split('/');
    const base = stripIpv4MappedPrefix(baseRaw);
    const prefix = Number(prefixRaw);
    const ipInt = parseIpv4ToInt(cleanIp);
    const baseInt = parseIpv4ToInt(base);
    if (ipInt !== null && baseInt !== null && Number.isInteger(prefix) && prefix >= 0 && prefix <= 32) {
      if (prefix === 0) return true;
      const mask = (0xffffffff << (32 - prefix)) >>> 0;
      return (ipInt & mask) === (baseInt & mask);
    }

    const ipV6 = parseIpv6ToHextets(cleanIp);
    const baseV6 = parseIpv6ToHextets(base);
    if (ipV6 && baseV6) {
      return ipv6MatchesPrefix(ipV6, baseV6, prefix);
    }
    return false;
  }

  const ipV6 = parseIpv6ToHextets(cleanIp);
  const entryV6 = parseIpv6ToHextets(cleanEntry);
  if (ipV6 && entryV6) {
    return ipv6MatchesPrefix(ipV6, entryV6, 128);
  }
  return false;
}

export function isIpExcludedByRule(ip, rule) {
  if (!ip || !rule || !rule.excludeIpList) return false;
  const entries = parseIpEntries(rule.excludeIpList);
  return entries.some((entry) => ipMatchesEntry(ip, entry));
}

export function ruleAppliesToContext(rule, subscriptionId = 0, shareId = 0) {
  if (!rule) return false;
  const scope = rule.scopeType || 'all';
  if (scope === 'all') return true;
  if (scope === 'subscription') {
    return subscriptionId > 0 && Number(rule.subscriptionId) === Number(subscriptionId);
  }
  if (scope === 'share') {
    return shareId > 0 && Number(rule.shareId) === Number(shareId);
  }
  return false;
}

export function findExcludedRulesForIp(ip, rules = [], subscriptionId = 0, shareId = 0) {
  if (!ip || !Array.isArray(rules)) return [];
  return [...rules]
    .filter((rule) => rule && rule.enabled && ruleAppliesToContext(rule, subscriptionId, shareId) && isIpExcludedByRule(ip, rule))
    .sort((a, b) => (Number(a.priority) || 0) - (Number(b.priority) || 0) || (Number(a.id) || 0) - (Number(b.id) || 0));
}

export function hasActiveAutoScraperRule(rules = [], subscriptionId = 0, shareId = 0) {
  if (!Array.isArray(rules)) return false;
  return rules.some(
    (rule) => rule && rule.enabled && rule.matchType === 'auto_scraper' && ruleAppliesToContext(rule, subscriptionId, shareId)
  );
}

export function findMatchingIpRule(ip, rules = [], subscriptionId = 0, shareId = 0) {
  if (!ip || !Array.isArray(rules)) return null;
  const sorted = [...rules]
    .filter(
      (rule) =>
        rule &&
        rule.enabled &&
        rule.matchType === 'ip_cidr' &&
        ruleAppliesToContext(rule, subscriptionId, shareId) &&
        !isIpExcludedByRule(ip, rule)
    )
    .sort((a, b) => (Number(a.priority) || 0) - (Number(b.priority) || 0) || (Number(a.id) || 0) - (Number(b.id) || 0));

  for (const rule of sorted) {
    const entries = parseIpEntries(rule.ipList);
    if (entries.some((entry) => ipMatchesEntry(ip, entry))) {
      return rule;
    }
  }
  return null;
}

export function formatDecoyTargetLabel(rule, subscriptions = [], t) {
  if (!rule) return '';
  if (rule.targetType === 'subscription') {
    const matchedSub = subscriptions.find((item) => Number(item.id) === Number(rule.targetSubscriptionId));
    const name = matchedSub?.name || `#${rule.targetSubscriptionId}`;
    return t('subscriptions.decoy.targetLabelSubscription', { name });
  }
  const groups = Array.isArray(rule.targetGroups) ? rule.targetGroups.filter(Boolean) : [];
  if (groups.length === 0) {
    return t('subscriptions.decoy.targetLabelBlackhole');
  }
  return t('subscriptions.decoy.targetLabelGroups', { groups: groups.join(', ') });
}

export function formatDecoyTime(value) {
  if (!value) return '—';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return String(value);
  return date.toLocaleString();
}
