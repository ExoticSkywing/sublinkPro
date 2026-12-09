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

export function ipMatchesEntry(ip, entry) {
  const cleanIp = String(ip || '')
    .trim()
    .toLowerCase();
  const cleanEntry = String(entry || '')
    .trim()
    .toLowerCase();
  if (!cleanIp || !cleanEntry) return false;
  if (cleanIp === cleanEntry) return true;

  if (cleanEntry.includes('/')) {
    const [base, prefixRaw] = cleanEntry.split('/');
    const prefix = Number(prefixRaw);
    const ipInt = parseIpv4ToInt(cleanIp);
    const baseInt = parseIpv4ToInt(base);
    if (ipInt !== null && baseInt !== null && Number.isInteger(prefix) && prefix >= 0 && prefix <= 32) {
      if (prefix === 0) return true;
      const mask = (0xffffffff << (32 - prefix)) >>> 0;
      return (ipInt & mask) === (baseInt & mask);
    }
  }
  return false;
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

export function findMatchingIpRule(ip, rules = [], subscriptionId = 0, shareId = 0) {
  if (!ip || !Array.isArray(rules)) return null;
  const sorted = [...rules]
    .filter((rule) => rule && rule.enabled && rule.matchType === 'ip_cidr' && ruleAppliesToContext(rule, subscriptionId, shareId))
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
