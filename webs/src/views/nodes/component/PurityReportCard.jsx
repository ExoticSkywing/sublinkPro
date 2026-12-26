import PropTypes from 'prop-types';
import { useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';

// material-ui
import { useTheme, alpha } from '@mui/material/styles';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Collapse from '@mui/material/Collapse';
import Divider from '@mui/material/Divider';
import IconButton from '@mui/material/IconButton';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

// icons
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutline';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import DnsIcon from '@mui/icons-material/Dns';
import ErrorOutlineIcon from '@mui/icons-material/ErrorOutline';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import HubIcon from '@mui/icons-material/Hub';
import KeyIcon from '@mui/icons-material/Key';
import PublicIcon from '@mui/icons-material/Public';
import SecurityIcon from '@mui/icons-material/Security';
import ShieldOutlinedIcon from '@mui/icons-material/ShieldOutlined';
import TravelExploreIcon from '@mui/icons-material/TravelExplore';
import TuneIcon from '@mui/icons-material/Tune';
import VerifiedUserIcon from '@mui/icons-material/VerifiedUser';

import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { withAlpha } from 'utils/colorUtils';
import { normalizeCountryCode } from 'utils/countryDisplay';
import {
  formatDateTime,
  formatPuritySourceLabel,
  getFraudScoreDisplay,
  getRiskScoreChipSx,
  isoToFlag,
  parsePurityDetail,
  SCAMALYTICS_BLACKLIST_KEYS,
  SCAMALYTICS_PROXY_KEYS
} from '../utils';
import { getNodeIconButtonSx, getNodeThemeTokens } from '../nodeTheme';
import PurityTierChip from './PurityTierChip';
import IpAttributeChip from './IpAttributeChip';

const EGRESS_GRADE_PALETTE = {
  S: { light: '#059669', dark: '#34d399' },
  A: { light: '#16a34a', dark: '#4ade80' },
  B: { light: '#2563eb', dark: '#60a5fa' },
  C: { light: '#d97706', dark: '#fbbf24' },
  D: { light: '#ea580c', dark: '#fb923c' },
  F: { light: '#dc2626', dark: '#f87171' }
};

const CONFIDENCE_PALETTE = {
  high: { light: '#059669', dark: '#34d399' },
  medium: { light: '#2563eb', dark: '#60a5fa' },
  low: { light: '#d97706', dark: '#fbbf24' }
};

const formatFactorDelta = (delta, isBonus) => {
  const num = Math.abs(Number(delta || 0));
  if (Number.isNaN(num)) return isBonus ? '+0' : '-0';
  const formatted = Number.isInteger(num) ? String(num) : num.toFixed(1).replace(/\.0$/, '');
  return `${isBonus ? '+' : '-'}${formatted}`;
};

const formatCountryTag = (code) => {
  const clean = normalizeCountryCode(code);
  if (!clean) return '';
  const flag = isoToFlag(clean);
  return flag ? `${flag} ${clean}` : clean;
};

const isNonThreatClassificationLabel = (label) => {
  if (typeof label !== 'string') return false;
  const normalized = label.trim().toLowerCase();
  return normalized.includes('datacenter') || normalized.includes('机房');
};

const truncateText = (text, maxLen = 24) => {
  if (typeof text !== 'string') return '';
  const trimmed = text.trim();
  if (trimmed.length <= maxLen) return trimmed;
  return `${trimmed.slice(0, maxLen - 1)}…`;
};

const normalizeSupportPercent = (ratio) => {
  if (typeof ratio !== 'number' || Number.isNaN(ratio) || ratio < 0) return null;
  const pct = ratio <= 1 ? ratio * 100 : ratio;
  return Math.max(0, Math.min(100, Math.round(pct)));
};

/**
 * 通用三层渐进式 IP 纯净度深度报告卡片
 * - 自动兼容 Purity Engine v2（25+ 多源共识 + 加减分明细 + 折叠明细三页签）与历史 v1 四源报告
 * - 供 NodeDetailsPanel 与独立 IpObservatoryDialog 共同复用
 */
export default function PurityReportCard({
  node = null,
  report = null,
  ip = '',
  defaultExpanded = false,
  checking = false,
  loadingDetail = false,
  onDeepCheck = null,
  onOpenSettings = null,
  onCopy = null,
  sx
}) {
  const theme = useTheme();
  const { t, i18n } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const tokens = useMemo(() => getNodeThemeTokens(theme, isDark), [theme, isDark]);
  const isZh = (i18n.resolvedLanguage || i18n.language || '').toLowerCase().startsWith('zh');

  const parsed = useMemo(
    () => parsePurityDetail(report !== undefined && report !== null ? report : node?.PurityDetail),
    [report, node?.PurityDetail]
  );

  const isV2 = Boolean(
    parsed &&
    (Number(parsed.version) >= 2 ||
      Array.isArray(parsed.factors) ||
      Array.isArray(parsed.providerItems) ||
      typeof parsed.cleanScore === 'number' ||
      Boolean(parsed.egressGrade))
  );

  const reportIdentity = `${node?.ID || ''}|${ip || ''}|${parsed?.ip || ''}|${parsed?.checkedAt || ''}`;
  const [expanded, setExpanded] = useState(Boolean(defaultExpanded));
  const [activeTab, setActiveTab] = useState('sources');

  useEffect(() => {
    setExpanded(Boolean(defaultExpanded));
    setActiveTab('sources');
  }, [reportIdentity, defaultExpanded]);

  const successTint = isDark ? '#4ade80' : '#15803d';
  const dangerTint = isDark ? '#f87171' : '#dc2626';
  const warningTint = isDark ? '#fbbf24' : '#d97706';
  const infoTint = isDark ? '#60a5fa' : '#2563eb';
  const neutralTint = tokens.secondaryText;

  // ========== 公共 Scamalytics 深度数据解析（v1 & v2 共用） ==========
  const scamalyticsData = parsed?.scamalytics || null;
  const hasScamalyticsMetrics =
    Boolean(scamalyticsData) &&
    (typeof scamalyticsData.score === 'number' ||
      Boolean(scamalyticsData.blacklists && Object.keys(scamalyticsData.blacklists).length > 0) ||
      Boolean(scamalyticsData.proxies && Object.keys(scamalyticsData.proxies).length > 0));

  const blacklistEntries = useMemo(() => {
    const rawMap = scamalyticsData?.blacklists && typeof scamalyticsData.blacklists === 'object' ? scamalyticsData.blacklists : null;
    if (!rawMap) return [];
    const extraKeys = Object.keys(rawMap).filter((k) => !SCAMALYTICS_BLACKLIST_KEYS.includes(k));
    return [...SCAMALYTICS_BLACKLIST_KEYS, ...extraKeys].map((name) => ({
      name,
      listed: Boolean(rawMap[name])
    }));
  }, [scamalyticsData]);

  const proxyEntries = useMemo(() => {
    const rawMap = scamalyticsData?.proxies && typeof scamalyticsData.proxies === 'object' ? scamalyticsData.proxies : null;
    if (!rawMap) return [];
    const extraKeys = Object.keys(rawMap).filter((k) => !SCAMALYTICS_PROXY_KEYS.includes(k));
    return [...SCAMALYTICS_PROXY_KEYS, ...extraKeys].map((name) => ({
      name,
      flagged: Boolean(rawMap[name])
    }));
  }, [scamalyticsData]);

  // ========== v2 结构化数据提取 ==========
  const okProviders = useMemo(
    () => (Array.isArray(parsed?.providerItems) ? parsed.providerItems.filter((item) => item && item.status === 'ok') : []),
    [parsed?.providerItems]
  );

  const skippedProviders = useMemo(
    () => (Array.isArray(parsed?.providerItems) ? parsed.providerItems.filter((item) => item && item.status !== 'ok') : []),
    [parsed?.providerItems]
  );

  const factors = useMemo(() => (Array.isArray(parsed?.factors) ? parsed.factors.filter(Boolean) : []), [parsed?.factors]);

  const cidrHits = useMemo(
    () => (Array.isArray(parsed?.cidrHits) ? parsed.cidrHits.filter((item) => item && !isNonThreatClassificationLabel(item)) : []),
    [parsed?.cidrHits]
  );

  const dnsblHits = useMemo(() => (Array.isArray(parsed?.dnsbl?.hits) ? parsed.dnsbl.hits.filter(Boolean) : []), [parsed?.dnsbl?.hits]);

  const dnsblChecked = typeof parsed?.dnsbl?.checked === 'number' ? parsed.dnsbl.checked : 0;

  const geoBreakdown = useMemo(() => {
    const raw = Array.isArray(parsed?.geoConsistency?.breakdown) ? parsed.geoConsistency.breakdown : [];
    const mergedMap = new Map();
    raw.forEach((entry) => {
      if (!entry || !entry.country) return;
      const normalizedCountry = normalizeCountryCode(entry.country);
      if (!normalizedCountry) return;
      const count = Math.max(0, Number(entry.count || 0));
      mergedMap.set(normalizedCountry, (mergedMap.get(normalizedCountry) || 0) + count);
    });
    return Array.from(mergedMap.entries())
      .map(([country, count]) => ({ country, count }))
      .sort((a, b) => b.count - a.count);
  }, [parsed?.geoConsistency?.breakdown]);

  const geoTotalVotes = useMemo(() => geoBreakdown.reduce((sum, item) => sum + Math.max(0, Number(item.count || 0)), 0), [geoBreakdown]);

  const scamalyticsListedCount = useMemo(() => blacklistEntries.filter((item) => item.listed).length, [blacklistEntries]);
  const computedThreatHits = cidrHits.length + dnsblHits.length + scamalyticsListedCount;
  const totalThreatHits =
    typeof parsed?.blacklistHits === 'number' && !Number.isNaN(parsed.blacklistHits) && parsed.blacklistHits >= 0
      ? parsed.blacklistHits
      : computedThreatHits;

  // ========== v1 旧版兼容源卡片 ==========
  const puritySources = Array.isArray(parsed?.sources) ? parsed.sources.filter(Boolean) : [];
  const ipqueryRiskFlags = useMemo(() => {
    const ipq = parsed?.ipquery;
    if (!ipq) return [];
    const flags = [];
    if (ipq.isDatacenter) flags.push({ key: 'datacenter', label: t('nodes.purity.sources.flags.datacenter'), severity: 'warning' });
    if (ipq.isVpn) flags.push({ key: 'vpn', label: t('nodes.purity.sources.flags.vpn'), severity: 'error' });
    if (ipq.isProxy) flags.push({ key: 'proxy', label: t('nodes.purity.sources.flags.proxy'), severity: 'error' });
    if (ipq.isTor) flags.push({ key: 'tor', label: t('nodes.purity.sources.flags.tor'), severity: 'error' });
    if (ipq.isMobile) flags.push({ key: 'mobile', label: t('nodes.purity.sources.flags.mobile'), severity: 'info' });
    return flags;
  }, [parsed?.ipquery, t]);

  const renderScamalyticsBlock = () => {
    if (!hasScamalyticsMetrics && !parsed?.scamalyticsSkipped) return null;

    return (
      <Stack spacing={0.9}>
        {parsed?.scamalyticsSkipped && (
          <Alert severity="info" variant="outlined" sx={{ py: 0.25, borderRadius: 1.75, '& .MuiAlert-message': { fontSize: 11.5 } }}>
            {t('nodes.purity.panel.scamalyticsSkipped')}
            {parsed.scamalyticsReason ? ` (${parsed.scamalyticsReason})` : ''}
          </Alert>
        )}

        {hasScamalyticsMetrics && (
          <Box
            sx={{
              p: 1.15,
              borderRadius: 1.75,
              bgcolor: tokens.nestedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder
            }}
          >
            <Stack spacing={0.9}>
              <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.75} flexWrap="wrap" useFlexGap>
                <Typography variant="caption" fontWeight={700} color="text.primary">
                  Scamalytics
                </Typography>
                <Stack direction="row" spacing={0.6} flexWrap="wrap" useFlexGap>
                  {typeof scamalyticsData.score === 'number' && (
                    <Chip
                      size="small"
                      variant="outlined"
                      label={t('nodes.purity.sources.fraudScore', { score: scamalyticsData.score })}
                      sx={[getFraudScoreDisplay(scamalyticsData.score, 'success').sx, { height: 20, fontSize: 10.5 }]}
                    />
                  )}
                  {typeof scamalyticsData.residentialProxyScore === 'number' && scamalyticsData.residentialProxyScore > 0 && (
                    <Chip
                      size="small"
                      variant="outlined"
                      color="warning"
                      label={t('nodes.purity.sources.residentialProxyScore', { score: scamalyticsData.residentialProxyScore })}
                      sx={{ height: 20, fontSize: 10.5 }}
                    />
                  )}
                  {scamalyticsData.lastProxyProvider && (
                    <Chip
                      size="small"
                      variant="outlined"
                      color="warning"
                      label={t('nodes.purity.sources.lastProxyProvider', { provider: scamalyticsData.lastProxyProvider })}
                      sx={{ height: 20, fontSize: 10.5 }}
                    />
                  )}
                </Stack>
              </Stack>

              {(blacklistEntries.length > 0 || proxyEntries.length > 0) && (
                <Box
                  sx={{
                    display: 'grid',
                    gridTemplateColumns: {
                      xs: '1fr',
                      sm: blacklistEntries.length > 0 && proxyEntries.length > 0 ? 'repeat(2, minmax(0, 1fr))' : '1fr'
                    },
                    gap: 1
                  }}
                >
                  {blacklistEntries.length > 0 && (
                    <Box sx={{ minWidth: 0 }}>
                      <Typography
                        variant="caption"
                        color="text.secondary"
                        display="block"
                        sx={{ mb: 0.5, fontWeight: 600, fontSize: 10.5 }}
                      >
                        {t('nodes.purity.sources.externalBlacklists')}
                      </Typography>
                      <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                        {blacklistEntries.map((item) => {
                          const tint = item.listed ? dangerTint : successTint;
                          return (
                            <Tooltip
                              key={`bl-${item.name}`}
                              title={`${item.name}: ${item.listed ? t('nodes.purity.sources.listed') : t('nodes.purity.sources.clean')}`}
                              arrow
                            >
                              <Chip
                                size="small"
                                icon={
                                  item.listed ? (
                                    <ErrorOutlineIcon sx={{ fontSize: '13px !important', color: `${tint} !important` }} />
                                  ) : (
                                    <CheckCircleOutlineIcon sx={{ fontSize: '13px !important', color: `${tint} !important` }} />
                                  )
                                }
                                label={item.name}
                                variant="outlined"
                                sx={{
                                  height: 20,
                                  fontSize: 10.5,
                                  fontWeight: item.listed ? 700 : 500,
                                  color: tint,
                                  bgcolor: withAlpha(tint, isDark ? 0.14 : 0.08),
                                  borderColor: withAlpha(tint, isDark ? 0.4 : 0.3)
                                }}
                              />
                            </Tooltip>
                          );
                        })}
                      </Stack>
                    </Box>
                  )}

                  {proxyEntries.length > 0 && (
                    <Box sx={{ minWidth: 0 }}>
                      <Typography
                        variant="caption"
                        color="text.secondary"
                        display="block"
                        sx={{ mb: 0.5, fontWeight: 600, fontSize: 10.5 }}
                      >
                        {t('nodes.purity.sources.proxyRisks')}
                      </Typography>
                      <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                        {proxyEntries.map((item) => {
                          const tint = item.flagged ? warningTint : successTint;
                          return (
                            <Tooltip
                              key={`proxy-${item.name}`}
                              title={`${item.name}: ${item.flagged ? t('nodes.purity.sources.flagged') : t('nodes.purity.sources.clean')}`}
                              arrow
                            >
                              <Chip
                                size="small"
                                icon={
                                  item.flagged ? (
                                    <ErrorOutlineIcon sx={{ fontSize: '13px !important', color: `${tint} !important` }} />
                                  ) : (
                                    <CheckCircleOutlineIcon sx={{ fontSize: '13px !important', color: `${tint} !important` }} />
                                  )
                                }
                                label={item.name}
                                variant="outlined"
                                sx={{
                                  height: 20,
                                  fontSize: 10.5,
                                  fontWeight: item.flagged ? 700 : 500,
                                  color: item.flagged ? tint : 'text.secondary',
                                  bgcolor: withAlpha(tint, isDark ? (item.flagged ? 0.16 : 0.08) : item.flagged ? 0.1 : 0.05),
                                  borderColor: withAlpha(tint, isDark ? (item.flagged ? 0.42 : 0.25) : item.flagged ? 0.32 : 0.22)
                                }}
                              />
                            </Tooltip>
                          );
                        })}
                      </Stack>
                    </Box>
                  )}
                </Box>
              )}
            </Stack>
          </Box>
        )}
      </Stack>
    );
  };

  const renderProviderNetTypeBadge = (netType) => {
    const raw = typeof netType === 'string' ? netType.trim() : '';
    if (!raw) return null;
    const normalized = raw.toLowerCase();

    if (normalized === 'residential' || normalized === 'isp' || normalized === 'fixed_line_isp') {
      return <IpAttributeChip kind="residential" label={t('nodes.purity.v2.netTypes.residential')} compact />;
    }
    if (normalized === 'datacenter' || normalized === 'hosting' || normalized === 'cloud' || normalized === 'dc') {
      return <IpAttributeChip kind="datacenter" label={t('nodes.purity.v2.netTypes.datacenter')} compact />;
    }
    if (normalized === 'native') {
      return <IpAttributeChip kind="native" label={t('nodeConditions.ipType.native')} compact />;
    }
    if (normalized === 'broadcast') {
      return <IpAttributeChip kind="broadcast" label={t('nodeConditions.ipType.broadcast')} compact />;
    }
    if (normalized === 'mobile' || normalized === 'cellular') {
      return (
        <Chip
          size="small"
          variant="outlined"
          label={t('nodes.purity.v2.netTypes.mobile')}
          sx={{
            height: 18,
            fontSize: 10,
            fontWeight: 600,
            color: infoTint,
            bgcolor: withAlpha(infoTint, isDark ? 0.16 : 0.09),
            borderColor: withAlpha(infoTint, isDark ? 0.38 : 0.28),
            '& .MuiChip-label': { px: 0.65 }
          }}
        />
      );
    }

    const translated = t(`nodes.purity.v2.netTypes.${normalized}`, { defaultValue: raw });
    return (
      <Chip
        size="small"
        variant="outlined"
        label={translated}
        sx={{
          height: 18,
          fontSize: 10,
          fontWeight: 500,
          color: 'text.secondary',
          borderColor: tokens.softBorder,
          '& .MuiChip-label': { px: 0.65 }
        }}
      />
    );
  };

  // ========== 渲染 v2 三层渐进报告主体 ==========
  const renderV2Body = () => {
    const gradeKey = String(parsed.egressGrade || parsed.tier || 'B').toUpperCase();
    const gradeColors = EGRESS_GRADE_PALETTE[gradeKey] || EGRESS_GRADE_PALETTE.B;
    const gradeAccent = isDark ? gradeColors.dark : gradeColors.light;

    const cleanScore =
      typeof parsed.cleanScore === 'number' && !Number.isNaN(parsed.cleanScore)
        ? Math.max(0, Math.min(100, Math.round(parsed.cleanScore)))
        : typeof parsed.score === 'number' && !Number.isNaN(parsed.score)
          ? Math.max(0, Math.min(100, Math.round(100 - parsed.score)))
          : null;

    const verdictKey = typeof parsed.verdict === 'string' ? parsed.verdict.trim().toLowerCase() : '';
    const verdictLabel = verdictKey ? t(`nodes.purity.v2.verdicts.${verdictKey}`, { defaultValue: verdictKey }) : '';

    const confidenceKey = typeof parsed.confidence === 'string' ? parsed.confidence.trim().toLowerCase() : 'medium';
    const confColors = CONFIDENCE_PALETTE[confidenceKey] || CONFIDENCE_PALETTE.medium;
    const confAccent = isDark ? confColors.dark : confColors.light;
    const confLabel = t(`nodes.purity.v2.confidence.${confidenceKey}`, { defaultValue: confidenceKey });
    const sourceCount = Number(parsed.sourceCount || okProviders.length || 0);

    const hostingVotes = parsed.hostingVotes && parsed.hostingVotes.total > 0 ? parsed.hostingVotes : null;
    const proxyVotes = parsed.proxyVotes && parsed.proxyVotes.total > 0 ? parsed.proxyVotes : null;
    const asnProfile = parsed.asnProfile || null;
    const geoConsistency = parsed.geoConsistency || null;
    const normalizedPrimaryCountry = normalizeCountryCode(geoConsistency?.primaryCountry || geoBreakdown[0]?.country || '');
    const normalizedRegCountry = normalizeCountryCode(geoConsistency?.regCountry || '');
    const supportPct = normalizeSupportPercent(geoConsistency?.supportRatio);
    const hasGeoMismatch =
      Boolean(normalizedRegCountry) &&
      Boolean(normalizedPrimaryCountry) &&
      normalizedRegCountry.toUpperCase() !== normalizedPrimaryCountry.toUpperCase();

    const abuseMultiplier =
      typeof asnProfile?.abuseMultiplier === 'number' && !Number.isNaN(asnProfile.abuseMultiplier) ? asnProfile.abuseMultiplier : null;
    const highAbuse = abuseMultiplier !== null && abuseMultiplier >= 1.5;

    const tier2ItemCount = okProviders.length || sourceCount;

    const tabOptions = [
      {
        id: 'sources',
        icon: <HubIcon sx={{ fontSize: 13.5 }} />,
        label: t('nodes.purity.v2.tabs.sources'),
        badge: okProviders.length > 0 ? String(okProviders.length) : '',
        badgeTone: 'default'
      },
      {
        id: 'threats',
        icon: <SecurityIcon sx={{ fontSize: 13.5 }} />,
        label: t('nodes.purity.v2.tabs.threats'),
        badge: totalThreatHits > 0 ? String(totalThreatHits) : '0',
        badgeTone: totalThreatHits > 0 ? 'danger' : 'success'
      },
      {
        id: 'asnGeo',
        icon: <PublicIcon sx={{ fontSize: 13.5 }} />,
        label: t('nodes.purity.v2.tabs.asnGeo'),
        badge: geoBreakdown.length > 0 ? String(geoBreakdown.length) : '',
        badgeTone: 'default'
      }
    ];

    return (
      <Stack spacing={1.1} sx={{ mt: 1.15 }}>
        {/* Tier 1A：核心纯净度评分与置信度总结条 */}
        <Box
          sx={{
            px: 1.25,
            py: 0.95,
            borderRadius: 1.75,
            bgcolor: withAlpha(gradeAccent, isDark ? 0.11 : 0.06),
            border: '1px solid',
            borderColor: withAlpha(gradeAccent, isDark ? 0.34 : 0.24)
          }}
        >
          <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
            <Stack direction="row" alignItems="center" spacing={0.85} flexWrap="wrap" useFlexGap>
              {cleanScore !== null && (
                <Stack direction="row" alignItems="baseline" spacing={0.4}>
                  <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, fontWeight: 600 }}>
                    {t('nodes.purity.v2.cleanScoreLabel')}
                  </Typography>
                  <Typography
                    variant="subtitle1"
                    sx={{
                      fontWeight: 800,
                      fontSize: 17,
                      lineHeight: 1.1,
                      color: gradeAccent,
                      fontVariantNumeric: 'tabular-nums'
                    }}
                  >
                    {cleanScore}
                  </Typography>
                  <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, fontVariantNumeric: 'tabular-nums' }}>
                    /100
                  </Typography>
                </Stack>
              )}

              <Chip
                size="small"
                label={
                  verdictLabel
                    ? t('nodes.purity.v2.gradeVerdict', { grade: gradeKey, verdict: verdictLabel })
                    : t('nodes.purity.v2.gradeOnly', { grade: gradeKey })
                }
                sx={{
                  height: 21,
                  fontSize: 11,
                  fontWeight: 700,
                  color: gradeAccent,
                  bgcolor: withAlpha(gradeAccent, isDark ? 0.18 : 0.12),
                  border: '1px solid',
                  borderColor: withAlpha(gradeAccent, isDark ? 0.44 : 0.32),
                  '& .MuiChip-label': { px: 0.85 }
                }}
              />

              <Tooltip title={t('nodes.purity.v2.confidenceTooltip', { level: confLabel, count: sourceCount })} arrow>
                <Chip
                  size="small"
                  variant="outlined"
                  label={
                    sourceCount > 0
                      ? t('nodes.purity.v2.confidenceWithCount', { level: confLabel, count: sourceCount })
                      : t('nodes.purity.v2.confidenceOnly', { level: confLabel })
                  }
                  sx={{
                    height: 21,
                    fontSize: 10.5,
                    fontWeight: 600,
                    color: confAccent,
                    bgcolor: withAlpha(confAccent, isDark ? 0.12 : 0.06),
                    borderColor: withAlpha(confAccent, isDark ? 0.36 : 0.25),
                    '& .MuiChip-label': { px: 0.75 }
                  }}
                />
              </Tooltip>

              {typeof parsed.isResidential === 'boolean' && (
                <IpAttributeChip
                  kind={parsed.isResidential ? 'residential' : 'datacenter'}
                  label={parsed.isResidential ? t('nodeConditions.residential.residential') : t('nodeConditions.residential.datacenter')}
                  compact
                />
              )}

              {typeof parsed.isBroadcast === 'boolean' && (
                <IpAttributeChip
                  kind={parsed.isBroadcast ? 'broadcast' : 'native'}
                  label={parsed.isBroadcast ? t('nodeConditions.ipType.broadcast') : t('nodeConditions.ipType.native')}
                  compact
                />
              )}
            </Stack>

            <Stack direction="row" alignItems="center" spacing={0.65} flexWrap="wrap" useFlexGap>
              {parsed.fromCache && (
                <Chip
                  size="small"
                  label={t('nodes.purity.panel.fromCacheBadge')}
                  color="info"
                  variant="outlined"
                  sx={{ height: 20, fontSize: 10.5 }}
                />
              )}
              {parsed.checkedAt && (
                <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10.5, fontVariantNumeric: 'tabular-nums' }}>
                  {t('nodes.purity.panel.checkedAt', { time: formatDateTime(parsed.checkedAt) })}
                </Typography>
              )}
            </Stack>
          </Stack>
        </Box>

        {/* Tier 1B：多维共识摘要胶囊（机房投票 / 代理投票 / 黑名单 / 定位共识 / ASN 概览） */}
        <Stack direction="row" spacing={0.65} flexWrap="wrap" useFlexGap alignItems="center">
          {hostingVotes && (
            <Chip
              size="small"
              variant="outlined"
              icon={<DnsIcon sx={{ fontSize: '13px !important' }} />}
              label={t('nodes.purity.v2.hostingVotes', { hit: hostingVotes.hit, total: hostingVotes.total })}
              sx={{
                height: 22,
                fontSize: 10.5,
                fontWeight: 600,
                fontVariantNumeric: 'tabular-nums',
                color: hostingVotes.hit > 0 ? warningTint : successTint,
                bgcolor: withAlpha(hostingVotes.hit > 0 ? warningTint : successTint, isDark ? 0.13 : 0.07),
                borderColor: withAlpha(hostingVotes.hit > 0 ? warningTint : successTint, isDark ? 0.35 : 0.25),
                '& .MuiChip-icon': { color: 'inherit' }
              }}
            />
          )}

          {proxyVotes && (
            <Chip
              size="small"
              variant="outlined"
              icon={<ShieldOutlinedIcon sx={{ fontSize: '13px !important' }} />}
              label={t('nodes.purity.v2.proxyVotes', { hit: proxyVotes.hit, total: proxyVotes.total })}
              sx={{
                height: 22,
                fontSize: 10.5,
                fontWeight: 600,
                fontVariantNumeric: 'tabular-nums',
                color: proxyVotes.hit > 0 ? dangerTint : successTint,
                bgcolor: withAlpha(proxyVotes.hit > 0 ? dangerTint : successTint, isDark ? 0.13 : 0.07),
                borderColor: withAlpha(proxyVotes.hit > 0 ? dangerTint : successTint, isDark ? 0.35 : 0.25),
                '& .MuiChip-icon': { color: 'inherit' }
              }}
            />
          )}

          <Chip
            size="small"
            variant="outlined"
            icon={
              totalThreatHits > 0 ? (
                <ErrorOutlineIcon sx={{ fontSize: '13px !important' }} />
              ) : (
                <CheckCircleOutlineIcon sx={{ fontSize: '13px !important' }} />
              )
            }
            label={totalThreatHits > 0 ? t('nodes.purity.v2.threatHits', { count: totalThreatHits }) : t('nodes.purity.v2.threatClean')}
            sx={{
              height: 22,
              fontSize: 10.5,
              fontWeight: 600,
              color: totalThreatHits > 0 ? dangerTint : successTint,
              bgcolor: withAlpha(totalThreatHits > 0 ? dangerTint : successTint, isDark ? 0.13 : 0.07),
              borderColor: withAlpha(totalThreatHits > 0 ? dangerTint : successTint, isDark ? 0.36 : 0.25),
              '& .MuiChip-icon': { color: 'inherit' }
            }}
          />

          {geoBreakdown.length > 0 && (
            <Tooltip
              title={
                normalizedRegCountry
                  ? t('nodes.purity.v2.geoRegTooltip', {
                      primary: normalizedPrimaryCountry || '-',
                      reg: normalizedRegCountry
                    })
                  : ''
              }
              arrow
            >
              <Chip
                size="small"
                variant="outlined"
                label={`${t('nodes.purity.v2.geoSummaryPrefix')} ${geoBreakdown
                  .slice(0, 3)
                  .map((b) => `${formatCountryTag(b.country)} ×${b.count}`)
                  .join(' · ')}${hasGeoMismatch ? ` (${t('nodes.purity.v2.regShort', { reg: normalizedRegCountry })})` : ''}`}
                sx={{
                  height: 22,
                  fontSize: 10.5,
                  fontWeight: 600,
                  color: hasGeoMismatch ? warningTint : tokens.primaryText,
                  bgcolor: hasGeoMismatch ? withAlpha(warningTint, isDark ? 0.12 : 0.07) : tokens.nestedPanelSurface,
                  borderColor: hasGeoMismatch ? withAlpha(warningTint, isDark ? 0.36 : 0.28) : tokens.softBorder
                }}
              />
            </Tooltip>
          )}

          {asnProfile?.asn && (
            <Tooltip title={[asnProfile.asn, asnProfile.name, asnProfile.type].filter(Boolean).join(' · ')} arrow>
              <Chip
                size="small"
                variant="outlined"
                label={`${asnProfile.asn}${asnProfile.name ? ` ${truncateText(asnProfile.name, 20)}` : ''}${
                  highAbuse ? ` · ${t('nodes.purity.v2.abuseMultiplierShort', { value: abuseMultiplier.toFixed(1) })}` : ''
                }`}
                sx={{
                  height: 22,
                  fontSize: 10.5,
                  fontWeight: highAbuse ? 700 : 500,
                  color: highAbuse ? dangerTint : tokens.secondaryText,
                  bgcolor: highAbuse ? withAlpha(dangerTint, isDark ? 0.13 : 0.07) : tokens.nestedPanelSurface,
                  borderColor: highAbuse ? withAlpha(dangerTint, isDark ? 0.38 : 0.28) : tokens.softBorder
                }}
              />
            </Tooltip>
          )}
        </Stack>

        {/* Tier 1C：评分加减分明细账单（Factor Ledger） */}
        {factors.length > 0 && (
          <Box
            sx={{
              px: 1.1,
              py: 0.85,
              borderRadius: 1.75,
              bgcolor: tokens.nestedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder
            }}
          >
            <Stack spacing={0.6}>
              <Typography
                variant="caption"
                color="text.secondary"
                sx={{ fontSize: 10.5, fontWeight: 700, letterSpacing: '0.02em', lineHeight: 1.2 }}
              >
                {t('nodes.purity.v2.factorLedgerTitle')}
              </Typography>
              <Stack direction="row" spacing={0.6} flexWrap="wrap" useFlexGap>
                {factors.map((factor, idx) => {
                  const isBonus = factor.kind === 'bonus' || (factor.kind !== 'penalty' && Number(factor.delta) > 0);
                  const tint = isBonus ? successTint : dangerTint;
                  const deltaText = formatFactorDelta(factor.delta, isBonus);
                  const factorName = t(`nodes.purity.v2.factors.${factor.key}`, { defaultValue: factor.key || '-' });
                  const detailText = typeof factor.detail === 'string' ? factor.detail.trim() : '';
                  const showInlineDetail = detailText && detailText.length <= 22;

                  const pill = (
                    <Box
                      key={`factor-${factor.key || idx}-${idx}`}
                      sx={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: 0.5,
                        px: 0.85,
                        py: 0.25,
                        borderRadius: 1.25,
                        bgcolor: withAlpha(tint, isDark ? 0.14 : 0.08),
                        border: '1px solid',
                        borderColor: withAlpha(tint, isDark ? 0.36 : 0.25),
                        color: tint,
                        lineHeight: 1.35
                      }}
                    >
                      <Box
                        sx={{
                          width: 5.5,
                          height: 5.5,
                          borderRadius: '50%',
                          bgcolor: tint,
                          flexShrink: 0
                        }}
                      />
                      <Typography
                        component="span"
                        variant="caption"
                        sx={{ fontWeight: 800, fontSize: 11, fontVariantNumeric: 'tabular-nums', color: 'inherit' }}
                      >
                        {deltaText}
                      </Typography>
                      <Typography component="span" variant="caption" sx={{ fontWeight: 600, fontSize: 11, color: 'inherit' }}>
                        {factorName}
                      </Typography>
                      {showInlineDetail && (
                        <Typography component="span" variant="caption" sx={{ fontSize: 10.5, color: 'text.secondary', fontWeight: 500 }}>
                          ({detailText})
                        </Typography>
                      )}
                    </Box>
                  );

                  return detailText ? (
                    <Tooltip key={`factor-tip-${factor.key || idx}-${idx}`} title={`${factorName}: ${detailText}`} arrow enterDelay={200}>
                      {pill}
                    </Tooltip>
                  ) : (
                    pill
                  );
                })}
              </Stack>
            </Stack>
          </Box>
        )}

        {/* Tier 2 折叠触发器（默认收起，零首屏负担） */}
        <Button
          size="small"
          fullWidth
          variant="text"
          onClick={() => setExpanded((prev) => !prev)}
          endIcon={
            <ExpandMoreIcon
              sx={{
                fontSize: 17,
                transform: expanded ? 'rotate(180deg)' : 'rotate(0deg)',
                transition: 'transform 0.2s ease'
              }}
            />
          }
          sx={{
            py: 0.45,
            px: 1.25,
            borderRadius: 1.5,
            justifyContent: 'space-between',
            textTransform: 'none',
            fontSize: 11.5,
            fontWeight: 600,
            color: tokens.secondaryText,
            bgcolor: isDark ? withAlpha(theme.palette.common.white, 0.03) : withAlpha(theme.palette.common.black, 0.025),
            border: '1px dashed',
            borderColor: tokens.softBorder,
            '&:hover': {
              color: theme.palette.primary.main,
              borderColor: withAlpha(theme.palette.primary.main, 0.45),
              bgcolor: withAlpha(theme.palette.primary.main, isDark ? 0.1 : 0.05)
            }
          }}
        >
          <span>{expanded ? t('nodes.purity.v2.collapseDetails') : t('nodes.purity.v2.expandDetails', { count: tier2ItemCount })}</span>
        </Button>

        {/* Tier 2 展开明细面板：轻量三页签切换 */}
        <Collapse in={expanded} unmountOnExit>
          <Stack spacing={1.1} sx={{ pt: 0.25 }}>
            {/* 轻量胶囊页签条 */}
            <Stack
              direction="row"
              spacing={0.55}
              flexWrap="wrap"
              useFlexGap
              sx={{
                p: 0.45,
                borderRadius: 1.75,
                bgcolor: tokens.nestedPanelSurface,
                border: '1px solid',
                borderColor: tokens.softBorder
              }}
            >
              {tabOptions.map((tab) => {
                const selected = activeTab === tab.id;
                const badgeColor = tab.badgeTone === 'danger' ? dangerTint : tab.badgeTone === 'success' ? successTint : neutralTint;
                return (
                  <Button
                    key={tab.id}
                    size="small"
                    onClick={() => setActiveTab(tab.id)}
                    startIcon={tab.icon}
                    sx={{
                      flex: { xs: '1 1 auto', sm: '0 1 auto' },
                      minHeight: 28,
                      px: 1.1,
                      py: 0.3,
                      borderRadius: 1.35,
                      textTransform: 'none',
                      fontSize: 11.5,
                      fontWeight: selected ? 700 : 500,
                      color: selected ? theme.palette.primary.main : tokens.secondaryText,
                      bgcolor: selected ? withAlpha(theme.palette.primary.main, isDark ? 0.18 : 0.1) : 'transparent',
                      border: '1px solid',
                      borderColor: selected ? withAlpha(theme.palette.primary.main, isDark ? 0.42 : 0.28) : 'transparent',
                      '&:hover': {
                        bgcolor: selected
                          ? withAlpha(theme.palette.primary.main, isDark ? 0.22 : 0.13)
                          : withAlpha(theme.palette.primary.main, isDark ? 0.08 : 0.04)
                      }
                    }}
                  >
                    <span>{tab.label}</span>
                    {tab.badge && (
                      <Box
                        component="span"
                        sx={{
                          ml: 0.65,
                          px: 0.55,
                          py: 0.05,
                          borderRadius: 1,
                          fontSize: 10,
                          fontWeight: 700,
                          lineHeight: 1.35,
                          fontVariantNumeric: 'tabular-nums',
                          color: selected && tab.badgeTone === 'default' ? theme.palette.primary.main : badgeColor,
                          bgcolor: withAlpha(
                            selected && tab.badgeTone === 'default' ? theme.palette.primary.main : badgeColor,
                            isDark ? 0.18 : 0.11
                          )
                        }}
                      >
                        {tab.badge}
                      </Box>
                    )}
                  </Button>
                );
              })}
            </Stack>

            {/* Tab 1: 各源投票 & 评分 */}
            {activeTab === 'sources' && (
              <Stack spacing={0.9}>
                {okProviders.length > 0 ? (
                  <Box
                    sx={{
                      display: 'grid',
                      gridTemplateColumns: {
                        xs: '1fr',
                        sm: 'repeat(2, minmax(0, 1fr))',
                        md: okProviders.length >= 3 ? 'repeat(3, minmax(0, 1fr))' : `repeat(${okProviders.length}, minmax(0, 1fr))`
                      },
                      gap: 0.85
                    }}
                  >
                    {okProviders.map((item, idx) => {
                      const sourceLabel = item.label || formatPuritySourceLabel(item.id) || item.id || '-';
                      const hasRisk = typeof item.riskScore === 'number' && !Number.isNaN(item.riskScore) && item.riskScore >= 0;
                      const countryLabel = formatCountryTag(item.country);
                      const detailLine = [item.asn, item.org, item.note].filter(Boolean).join(' · ');

                      return (
                        <Box
                          key={`prov-${item.id || idx}-${idx}`}
                          sx={{
                            p: 1,
                            borderRadius: 1.75,
                            bgcolor: tokens.nestedPanelSurface,
                            border: '1px solid',
                            borderColor: tokens.softBorder,
                            minWidth: 0
                          }}
                        >
                          <Stack spacing={0.6}>
                            <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5}>
                              <Typography variant="caption" fontWeight={700} color="text.primary" noWrap sx={{ fontSize: 11.5 }}>
                                {sourceLabel}
                              </Typography>
                              {hasRisk && (
                                <Chip
                                  size="small"
                                  variant="outlined"
                                  label={t('nodes.purity.sources.riskScore', { score: Math.round(item.riskScore) })}
                                  sx={[getRiskScoreChipSx(item.riskScore), { height: 19, fontSize: 10 }]}
                                />
                              )}
                            </Stack>

                            <Stack direction="row" spacing={0.45} flexWrap="wrap" useFlexGap alignItems="center">
                              {renderProviderNetTypeBadge(item.netType)}
                              {countryLabel && (
                                <Chip
                                  size="small"
                                  variant="outlined"
                                  label={countryLabel}
                                  sx={{
                                    height: 18,
                                    fontSize: 10,
                                    fontWeight: 500,
                                    borderColor: tokens.softBorder,
                                    '& .MuiChip-label': { px: 0.6 }
                                  }}
                                />
                              )}
                              {item.isProxy && (
                                <Chip
                                  size="small"
                                  variant="outlined"
                                  color="error"
                                  label={t('nodes.purity.sources.flags.proxy')}
                                  sx={{ height: 18, fontSize: 10, '& .MuiChip-label': { px: 0.6 } }}
                                />
                              )}
                              {item.isVpn && (
                                <Chip
                                  size="small"
                                  variant="outlined"
                                  color="warning"
                                  label={t('nodes.purity.sources.flags.vpn')}
                                  sx={{ height: 18, fontSize: 10, '& .MuiChip-label': { px: 0.6 } }}
                                />
                              )}
                              {item.isTor && (
                                <Chip
                                  size="small"
                                  variant="outlined"
                                  color="error"
                                  label={t('nodes.purity.sources.flags.tor')}
                                  sx={{ height: 18, fontSize: 10, '& .MuiChip-label': { px: 0.6 } }}
                                />
                              )}
                            </Stack>

                            {detailLine && (
                              <Tooltip title={detailLine} arrow enterDelay={250}>
                                <Typography
                                  variant="caption"
                                  color="text.secondary"
                                  sx={{
                                    fontSize: 10.5,
                                    lineHeight: 1.35,
                                    display: '-webkit-box',
                                    WebkitLineClamp: 2,
                                    WebkitBoxOrient: 'vertical',
                                    overflow: 'hidden',
                                    wordBreak: 'break-word'
                                  }}
                                >
                                  {detailLine}
                                </Typography>
                              </Tooltip>
                            )}
                          </Stack>
                        </Box>
                      );
                    })}
                  </Box>
                ) : (
                  <Typography variant="caption" color="text.secondary" sx={{ px: 0.5 }}>
                    {t('nodes.purity.v2.noProviderItems')}
                  </Typography>
                )}

                {skippedProviders.length > 0 && (
                  <Stack
                    direction="row"
                    alignItems="center"
                    justifyContent="space-between"
                    spacing={1}
                    flexWrap="wrap"
                    useFlexGap
                    sx={{
                      px: 1.1,
                      py: 0.7,
                      borderRadius: 1.5,
                      bgcolor: isDark ? withAlpha(theme.palette.common.white, 0.025) : withAlpha(theme.palette.common.black, 0.02),
                      border: '1px solid',
                      borderColor: tokens.subtleBorder
                    }}
                  >
                    <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, lineHeight: 1.4 }}>
                      {t('nodes.purity.v2.skippedOptionalSources', {
                        count: skippedProviders.length,
                        names: skippedProviders.map((item) => item.label || formatPuritySourceLabel(item.id) || item.id).join(' / ')
                      })}
                    </Typography>
                    {onOpenSettings && (
                      <Button
                        size="small"
                        variant="text"
                        startIcon={<KeyIcon sx={{ fontSize: 13 }} />}
                        onClick={onOpenSettings}
                        sx={{
                          minHeight: 24,
                          px: 0.85,
                          py: 0.15,
                          fontSize: 11,
                          fontWeight: 600,
                          textTransform: 'none',
                          whiteSpace: 'nowrap'
                        }}
                      >
                        {t('nodes.purity.v2.configureOptionalKeys')}
                      </Button>
                    )}
                  </Stack>
                )}
              </Stack>
            )}

            {/* Tab 2: 威胁表 & DNSBL */}
            {activeTab === 'threats' && (
              <Stack spacing={0.9}>
                <Box
                  sx={{
                    display: 'grid',
                    gridTemplateColumns: { xs: '1fr', sm: 'repeat(2, minmax(0, 1fr))' },
                    gap: 0.85
                  }}
                >
                  {/* 本地 17 份 CIDR 威胁与机房雷达 */}
                  <Box
                    sx={{
                      p: 1.1,
                      borderRadius: 1.75,
                      bgcolor: tokens.nestedPanelSurface,
                      border: '1px solid',
                      borderColor: tokens.softBorder
                    }}
                  >
                    <Stack spacing={0.7}>
                      <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5}>
                        <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 11.5 }}>
                          {t('nodes.purity.v2.cidrRadarTitle')}
                        </Typography>
                        <Chip
                          size="small"
                          variant="outlined"
                          label={
                            cidrHits.length > 0
                              ? t('nodes.purity.v2.hitCountBadge', { count: cidrHits.length })
                              : t('nodes.purity.v2.zeroHitBadge')
                          }
                          sx={{
                            height: 19,
                            fontSize: 10,
                            fontWeight: 700,
                            color: cidrHits.length > 0 ? dangerTint : successTint,
                            borderColor: withAlpha(cidrHits.length > 0 ? dangerTint : successTint, isDark ? 0.42 : 0.3),
                            bgcolor: withAlpha(cidrHits.length > 0 ? dangerTint : successTint, isDark ? 0.14 : 0.08)
                          }}
                        />
                      </Stack>

                      {cidrHits.length > 0 ? (
                        <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                          {cidrHits.map((listName) => (
                            <Chip
                              key={`cidr-${listName}`}
                              size="small"
                              variant="outlined"
                              icon={<ErrorOutlineIcon sx={{ fontSize: '13px !important', color: `${dangerTint} !important` }} />}
                              label={listName}
                              sx={{
                                height: 20,
                                fontSize: 10.5,
                                fontWeight: 600,
                                color: dangerTint,
                                bgcolor: withAlpha(dangerTint, isDark ? 0.14 : 0.08),
                                borderColor: withAlpha(dangerTint, isDark ? 0.4 : 0.28)
                              }}
                            />
                          ))}
                        </Stack>
                      ) : (
                        <Stack direction="row" alignItems="center" spacing={0.55}>
                          <CheckCircleOutlineIcon sx={{ fontSize: 14, color: successTint }} />
                          <Typography variant="caption" sx={{ color: successTint, fontSize: 11, fontWeight: 500 }}>
                            {t('nodes.purity.v2.cidrCleanText')}
                          </Typography>
                        </Stack>
                      )}
                    </Stack>
                  </Box>

                  {/* 16 路 DoH DNSBL 实时黑名单 */}
                  <Box
                    sx={{
                      p: 1.1,
                      borderRadius: 1.75,
                      bgcolor: tokens.nestedPanelSurface,
                      border: '1px solid',
                      borderColor: tokens.softBorder
                    }}
                  >
                    <Stack spacing={0.7}>
                      <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5}>
                        <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 11.5 }}>
                          {t('nodes.purity.v2.dnsblTitle')}
                        </Typography>
                        <Chip
                          size="small"
                          variant="outlined"
                          label={
                            dnsblChecked > 0
                              ? t('nodes.purity.v2.dnsblCheckedBadge', { checked: dnsblChecked, hits: dnsblHits.length })
                              : dnsblHits.length > 0
                                ? t('nodes.purity.v2.hitCountBadge', { count: dnsblHits.length })
                                : t('nodes.purity.v2.zeroHitBadge')
                          }
                          sx={{
                            height: 19,
                            fontSize: 10,
                            fontWeight: 700,
                            color: dnsblHits.length > 0 ? dangerTint : successTint,
                            borderColor: withAlpha(dnsblHits.length > 0 ? dangerTint : successTint, isDark ? 0.42 : 0.3),
                            bgcolor: withAlpha(dnsblHits.length > 0 ? dangerTint : successTint, isDark ? 0.14 : 0.08)
                          }}
                        />
                      </Stack>

                      {dnsblHits.length > 0 ? (
                        <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                          {dnsblHits.map((rblName) => (
                            <Chip
                              key={`dnsbl-${rblName}`}
                              size="small"
                              variant="outlined"
                              icon={<ErrorOutlineIcon sx={{ fontSize: '13px !important', color: `${dangerTint} !important` }} />}
                              label={rblName}
                              sx={{
                                height: 20,
                                fontSize: 10.5,
                                fontWeight: 600,
                                color: dangerTint,
                                bgcolor: withAlpha(dangerTint, isDark ? 0.14 : 0.08),
                                borderColor: withAlpha(dangerTint, isDark ? 0.4 : 0.28)
                              }}
                            />
                          ))}
                        </Stack>
                      ) : (
                        <Stack direction="row" alignItems="center" spacing={0.55}>
                          <CheckCircleOutlineIcon sx={{ fontSize: 14, color: successTint }} />
                          <Typography variant="caption" sx={{ color: successTint, fontSize: 11, fontWeight: 500 }}>
                            {dnsblChecked > 0
                              ? t('nodes.purity.v2.dnsblCleanWithCount', { count: dnsblChecked })
                              : t('nodes.purity.v2.dnsblCleanText')}
                          </Typography>
                        </Stack>
                      )}
                    </Stack>
                  </Box>
                </Box>

                {renderScamalyticsBlock()}
              </Stack>
            )}

            {/* Tab 3: ASN & 定位画像 */}
            {activeTab === 'asnGeo' && (
              <Box
                sx={{
                  display: 'grid',
                  gridTemplateColumns: { xs: '1fr', sm: 'repeat(2, minmax(0, 1fr))' },
                  gap: 0.85
                }}
              >
                {/* 多源地理定位一致性 */}
                <Box
                  sx={{
                    p: 1.15,
                    borderRadius: 1.75,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack spacing={0.85}>
                    <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5} flexWrap="wrap" useFlexGap>
                      <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 11.5 }}>
                        {t('nodes.purity.v2.geoConsistencyTitle')}
                      </Typography>
                      {normalizedRegCountry && (
                        <Chip
                          size="small"
                          variant="outlined"
                          label={
                            hasGeoMismatch
                              ? t('nodes.purity.v2.geoMismatchBadge', {
                                  reg: normalizedRegCountry,
                                  primary: normalizedPrimaryCountry || '-'
                                })
                              : t('nodes.purity.v2.geoNativeMatchBadge', { reg: normalizedRegCountry })
                          }
                          sx={{
                            height: 19,
                            fontSize: 10,
                            fontWeight: 700,
                            color: hasGeoMismatch ? warningTint : successTint,
                            borderColor: withAlpha(hasGeoMismatch ? warningTint : successTint, isDark ? 0.42 : 0.3),
                            bgcolor: withAlpha(hasGeoMismatch ? warningTint : successTint, isDark ? 0.14 : 0.08)
                          }}
                        />
                      )}
                    </Stack>

                    {(supportPct !== null || geoConsistency?.familyCount > 0) && (
                      <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11 }}>
                        {t('nodes.purity.v2.geoConsensusMeta', {
                          ratio: supportPct !== null ? `${supportPct}%` : '-',
                          families: geoConsistency?.familyCount || 0
                        })}
                      </Typography>
                    )}

                    {geoBreakdown.length > 0 ? (
                      <Stack spacing={0.65}>
                        {geoBreakdown.map((entry) => {
                          const count = Math.max(0, Number(entry.count || 0));
                          const pct = geoTotalVotes > 0 ? Math.round((count / geoTotalVotes) * 100) : 0;
                          const isPrimary =
                            entry.country.toUpperCase() === (normalizedPrimaryCountry || geoBreakdown[0]?.country || '').toUpperCase();

                          return (
                            <Box key={`geo-${entry.country}`}>
                              <Stack direction="row" alignItems="center" justifyContent="space-between" sx={{ mb: 0.25 }}>
                                <Typography
                                  variant="caption"
                                  sx={{
                                    fontSize: 11,
                                    fontWeight: isPrimary ? 700 : 500,
                                    color: isPrimary ? 'text.primary' : 'text.secondary'
                                  }}
                                >
                                  {formatCountryTag(entry.country)}
                                </Typography>
                                <Typography
                                  variant="caption"
                                  color="text.secondary"
                                  sx={{ fontSize: 10.5, fontVariantNumeric: 'tabular-nums' }}
                                >
                                  ×{count} ({pct}%)
                                </Typography>
                              </Stack>
                              <LinearProgress
                                variant="determinate"
                                value={pct}
                                sx={{
                                  height: 5,
                                  borderRadius: 99,
                                  bgcolor: isDark
                                    ? withAlpha(theme.palette.common.white, 0.08)
                                    : withAlpha(theme.palette.common.black, 0.07),
                                  '& .MuiLinearProgress-bar': {
                                    borderRadius: 99,
                                    bgcolor: isPrimary ? theme.palette.primary.main : withAlpha(tokens.secondaryText, 0.65)
                                  }
                                }}
                              />
                            </Box>
                          );
                        })}
                      </Stack>
                    ) : (
                      <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11 }}>
                        {t('nodes.purity.v2.noGeoData')}
                      </Typography>
                    )}
                  </Stack>
                </Box>

                {/* ASN 画像 */}
                <Box
                  sx={{
                    p: 1.15,
                    borderRadius: 1.75,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack spacing={0.8}>
                    <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 11.5 }}>
                      {t('nodes.purity.v2.asnProfileTitle')}
                    </Typography>

                    {asnProfile && (asnProfile.asn || asnProfile.name || asnProfile.type) ? (
                      <Box
                        sx={{
                          display: 'grid',
                          gridTemplateColumns: 'repeat(2, minmax(0, 1fr))',
                          gap: 0.85
                        }}
                      >
                        <Box sx={{ minWidth: 0 }}>
                          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10, display: 'block' }}>
                            ASN
                          </Typography>
                          <Typography variant="caption" fontWeight={700} sx={{ fontSize: 11.5, fontFamily: 'monospace' }}>
                            {asnProfile.asn || '-'}
                          </Typography>
                        </Box>

                        <Box sx={{ minWidth: 0 }}>
                          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10, display: 'block' }}>
                            {t('nodes.purity.v2.asnType')}
                          </Typography>
                          <Typography variant="caption" fontWeight={600} sx={{ fontSize: 11.5 }}>
                            {asnProfile.type || '-'}
                          </Typography>
                        </Box>

                        <Box sx={{ gridColumn: '1 / -1', minWidth: 0 }}>
                          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10, display: 'block' }}>
                            {t('nodes.purity.v2.asnOrg')}
                          </Typography>
                          <Typography variant="caption" fontWeight={600} sx={{ fontSize: 11.5, wordBreak: 'break-word' }}>
                            {asnProfile.name || '-'}
                          </Typography>
                        </Box>

                        <Box sx={{ minWidth: 0 }}>
                          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10, display: 'block' }}>
                            {t('nodes.purity.v2.asnAbuseRate')}
                          </Typography>
                          <Typography
                            variant="caption"
                            fontWeight={700}
                            sx={{
                              fontSize: 11.5,
                              fontVariantNumeric: 'tabular-nums',
                              color: highAbuse ? dangerTint : 'text.primary'
                            }}
                          >
                            {typeof asnProfile.abusePer10k === 'number' ? `${asnProfile.abusePer10k.toFixed(1)} / 10k` : '-'}
                            {abuseMultiplier !== null ? ` (${abuseMultiplier.toFixed(1)}x)` : ''}
                          </Typography>
                        </Box>

                        <Box sx={{ minWidth: 0 }}>
                          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10, display: 'block' }}>
                            {t('nodes.purity.v2.cidrNeighbors24')}
                          </Typography>
                          <Typography
                            variant="caption"
                            fontWeight={700}
                            sx={{
                              fontSize: 11.5,
                              fontVariantNumeric: 'tabular-nums',
                              color:
                                typeof asnProfile.cidrHitsIn24 === 'number'
                                  ? asnProfile.cidrHitsIn24 > 0
                                    ? dangerTint
                                    : successTint
                                  : 'text.primary'
                            }}
                          >
                            {typeof asnProfile.cidrHitsIn24 === 'number'
                              ? asnProfile.cidrHitsIn24 === 0
                                ? t('nodes.purity.v2.neighborsClean')
                                : t('nodes.purity.v2.neighborsHit', { count: asnProfile.cidrHitsIn24 })
                              : '-'}
                          </Typography>
                        </Box>
                      </Box>
                    ) : (
                      <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11 }}>
                        {t('nodes.purity.v2.noAsnData')}
                      </Typography>
                    )}
                  </Stack>
                </Box>
              </Box>
            )}
          </Stack>
        </Collapse>
      </Stack>
    );
  };

  // ========== 渲染 v1 历史报告主体（100% 向后兼容） ==========
  const renderV1Body = () => {
    const baseSourceCards = [];
    if (parsed?.ippure) {
      baseSourceCards.push({
        key: 'ippure',
        content: (
          <Box
            sx={{
              p: 1.1,
              borderRadius: 1.75,
              bgcolor: tokens.nestedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder,
              height: '100%'
            }}
          >
            <Stack spacing={0.7}>
              <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5}>
                <Typography variant="caption" fontWeight={700} color="text.primary">
                  IPPure
                </Typography>
                {typeof parsed.ippure.fraudScore === 'number' && (
                  <Chip
                    size="small"
                    variant="outlined"
                    label={t('nodes.purity.sources.fraudScore', { score: parsed.ippure.fraudScore })}
                    sx={[getFraudScoreDisplay(parsed.ippure.fraudScore, 'success').sx, { height: 20, fontSize: 10.5 }]}
                  />
                )}
              </Stack>
              <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                <IpAttributeChip
                  kind={parsed.ippure.isResidential ? 'residential' : 'datacenter'}
                  label={
                    parsed.ippure.isResidential ? t('nodeConditions.residential.residential') : t('nodeConditions.residential.datacenter')
                  }
                  compact
                />
                <IpAttributeChip
                  kind={parsed.ippure.isBroadcast ? 'broadcast' : 'native'}
                  label={parsed.ippure.isBroadcast ? t('nodeConditions.ipType.broadcast') : t('nodeConditions.ipType.native')}
                  compact
                />
              </Stack>
            </Stack>
          </Box>
        )
      });
    }

    if (parsed?.ipquery) {
      const ipqOrgText = [parsed.ipquery.isp, parsed.ipquery.org, parsed.ipquery.asn].filter(Boolean).join(' · ');
      baseSourceCards.push({
        key: 'ipquery',
        content: (
          <Box
            sx={{
              p: 1.1,
              borderRadius: 1.75,
              bgcolor: tokens.nestedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder,
              height: '100%'
            }}
          >
            <Stack spacing={0.7}>
              <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5}>
                <Typography variant="caption" fontWeight={700} color="text.primary">
                  ipquery.io
                </Typography>
                {typeof parsed.ipquery.riskScore === 'number' && (
                  <Chip
                    size="small"
                    variant="outlined"
                    label={t('nodes.purity.sources.riskScore', { score: parsed.ipquery.riskScore })}
                    sx={[getRiskScoreChipSx(parsed.ipquery.riskScore), { height: 20, fontSize: 10.5 }]}
                  />
                )}
              </Stack>
              <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                {ipqueryRiskFlags.length > 0 ? (
                  ipqueryRiskFlags.map((flag) => (
                    <Chip
                      key={`ipq-${flag.key}`}
                      size="small"
                      variant="outlined"
                      color={flag.severity}
                      label={flag.label}
                      sx={{ height: 20, fontSize: 10.5 }}
                    />
                  ))
                ) : (
                  <Chip
                    size="small"
                    variant="outlined"
                    color="success"
                    label={t('nodes.purity.sources.noRiskFlags')}
                    sx={{ height: 20, fontSize: 10.5 }}
                  />
                )}
              </Stack>
              {ipqOrgText && (
                <Tooltip title={ipqOrgText} arrow enterDelay={250}>
                  <Typography
                    variant="caption"
                    color="text.secondary"
                    sx={{
                      fontSize: 10.5,
                      lineHeight: 1.35,
                      display: '-webkit-box',
                      WebkitLineClamp: 2,
                      WebkitBoxOrient: 'vertical',
                      overflow: 'hidden',
                      wordBreak: 'break-word'
                    }}
                  >
                    {ipqOrgText}
                  </Typography>
                </Tooltip>
              )}
            </Stack>
          </Box>
        )
      });
    }

    if (parsed?.proxycheck) {
      baseSourceCards.push({
        key: 'proxycheck',
        content: (
          <Box
            sx={{
              p: 1.1,
              borderRadius: 1.75,
              bgcolor: tokens.nestedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder,
              height: '100%'
            }}
          >
            <Stack spacing={0.7}>
              <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.5}>
                <Typography variant="caption" fontWeight={700} color="text.primary">
                  ProxyCheck.io
                </Typography>
                {typeof parsed.proxycheck.risk === 'number' && (
                  <Chip
                    size="small"
                    variant="outlined"
                    label={t('nodes.purity.sources.riskScore', { score: parsed.proxycheck.risk })}
                    sx={[getRiskScoreChipSx(parsed.proxycheck.risk), { height: 20, fontSize: 10.5 }]}
                  />
                )}
              </Stack>
              <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                <Chip
                  size="small"
                  variant="outlined"
                  color={parsed.proxycheck.isProxy ? 'error' : 'success'}
                  label={parsed.proxycheck.isProxy ? t('nodes.purity.sources.proxyDetected') : t('nodes.purity.sources.proxyClean')}
                  sx={{ height: 20, fontSize: 10.5 }}
                />
                {parsed.proxycheck.type && (
                  <Chip size="small" variant="outlined" label={parsed.proxycheck.type} sx={{ height: 20, fontSize: 10.5 }} />
                )}
              </Stack>
              {parsed.proxycheck.provider && (
                <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10.5, lineHeight: 1.35, wordBreak: 'break-word' }}>
                  {t('nodes.purity.sources.provider', { provider: parsed.proxycheck.provider })}
                </Typography>
              )}
            </Stack>
          </Box>
        )
      });
    }

    return (
      <Stack spacing={1.25} sx={{ mt: 1.25 }}>
        <Stack direction="row" spacing={0.6} flexWrap="wrap" useFlexGap alignItems="center">
          {typeof parsed.score === 'number' && parsed.score >= 0 && (
            <Chip
              size="small"
              variant="outlined"
              label={t('nodes.purity.panel.compositeScore', { score: Math.round(parsed.score) })}
              sx={{ fontWeight: 600, height: 21, fontSize: 11 }}
            />
          )}
          {typeof parsed.rawScore === 'number' &&
            typeof parsed.score === 'number' &&
            Math.round(parsed.rawScore) !== Math.round(parsed.score) && (
              <Chip
                size="small"
                variant="outlined"
                label={t('nodes.purity.panel.rawScore', { score: Math.round(parsed.rawScore) })}
                sx={{ height: 21, fontSize: 11, opacity: 0.85 }}
              />
            )}
          {puritySources.map((src) => (
            <Chip
              key={`purity-src-${src}`}
              size="small"
              label={formatPuritySourceLabel(src)}
              color="primary"
              variant="outlined"
              sx={{ height: 21, fontSize: 11 }}
            />
          ))}
          {parsed.fromCache && (
            <Chip
              size="small"
              label={t('nodes.purity.panel.fromCacheBadge')}
              color="info"
              variant="outlined"
              sx={{ height: 21, fontSize: 11 }}
            />
          )}
          {parsed.checkedAt && (
            <Typography variant="caption" color="text.secondary" sx={{ ml: 'auto', fontSize: 11 }}>
              {t('nodes.purity.panel.checkedAt', { time: formatDateTime(parsed.checkedAt) })}
            </Typography>
          )}
        </Stack>

        {(baseSourceCards.length > 0 || hasScamalyticsMetrics) && <Divider sx={{ borderStyle: 'dashed' }} />}

        {baseSourceCards.length > 0 && (
          <Box
            sx={{
              display: 'grid',
              gridTemplateColumns: {
                xs: '1fr',
                sm:
                  baseSourceCards.length >= 3
                    ? 'repeat(3, minmax(0, 1fr))'
                    : baseSourceCards.length === 2
                      ? 'repeat(2, minmax(0, 1fr))'
                      : '1fr'
              },
              gap: 1
            }}
          >
            {baseSourceCards.map((card) => (
              <Box key={card.key} sx={{ minWidth: 0 }}>
                {card.content}
              </Box>
            ))}
          </Box>
        )}

        {renderScamalyticsBlock()}
      </Stack>
    );
  };

  const displayIp = ip || (!node ? parsed?.ip || '' : '');

  return (
    <Box
      sx={[
        {
          p: 1.5,
          borderRadius: 2.5,
          bgcolor: tokens.mutedPanelSurface,
          border: '1px solid',
          borderColor: tokens.panelBorder
        },
        ...(Array.isArray(sx) ? sx : sx ? [sx] : [])
      ]}
    >
      {/* 卡片顶栏：标题 + 目标 IP + 五档徽章 + 设置齿轮 + 深度体检按钮 */}
      <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
        <Stack direction="row" alignItems="center" spacing={1} sx={{ minWidth: 0 }}>
          <Box
            sx={{
              width: 28,
              height: 28,
              borderRadius: 1.5,
              bgcolor: alpha(theme.palette.success.main, isDark ? 0.16 : 0.1),
              color: 'success.main',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              flexShrink: 0
            }}
          >
            <VerifiedUserIcon sx={{ fontSize: 16 }} />
          </Box>
          <Box sx={{ minWidth: 0 }}>
            <Stack direction="row" alignItems="center" spacing={0.75} flexWrap="wrap" useFlexGap>
              <Typography variant="subtitle2" fontWeight={700} sx={{ fontSize: 13.5, lineHeight: 1.2 }}>
                {t('nodes.purity.panel.title')}
              </Typography>
              {displayIp && (
                <Stack
                  direction="row"
                  alignItems="center"
                  spacing={0.35}
                  sx={{
                    px: 0.75,
                    py: 0.15,
                    borderRadius: 1,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Typography variant="caption" sx={{ fontFamily: 'monospace', fontWeight: 700, fontSize: 11.5, color: 'text.primary' }}>
                    {displayIp}
                  </Typography>
                  {onCopy && (
                    <Tooltip title={t('common.copy')} arrow>
                      <IconButton
                        size="small"
                        onClick={() => onCopy(displayIp)}
                        sx={{ p: 0.15, color: 'text.secondary', '&:hover': { color: 'primary.main' } }}
                      >
                        <ContentCopyIcon sx={{ fontSize: 12 }} />
                      </IconButton>
                    </Tooltip>
                  )}
                </Stack>
              )}
            </Stack>
            <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11 }}>
              {isV2 ? t('nodes.purity.v2.subtitle') : t('nodes.purity.panel.subtitle')}
            </Typography>
          </Box>
        </Stack>

        <Stack direction="row" alignItems="center" spacing={0.75}>
          <PurityTierChip
            node={node}
            tier={parsed?.tier}
            score={typeof parsed?.score === 'number' ? parsed.score : undefined}
            detail={parsed}
            size="small"
          />

          {onOpenSettings && (
            <Tooltip title={t('nodes.puritySettings.openTooltip')} arrow>
              <IconButton
                size="small"
                onClick={onOpenSettings}
                sx={{
                  ...getNodeIconButtonSx(theme, tokens, theme.palette.primary.main),
                  width: 30,
                  height: 30,
                  borderRadius: 1.75
                }}
              >
                <TuneIcon sx={{ fontSize: 15 }} />
              </IconButton>
            </Tooltip>
          )}

          {onDeepCheck && (
            <Button
              size="small"
              variant="contained"
              color="primary"
              disabled={checking}
              onClick={onDeepCheck}
              startIcon={checking ? <CircularProgress size={13} color="inherit" /> : <TravelExploreIcon sx={{ fontSize: 15 }} />}
              sx={{
                height: 30,
                px: 1.25,
                borderRadius: 1.75,
                fontSize: 12,
                textTransform: 'none',
                fontWeight: 600,
                whiteSpace: 'nowrap'
              }}
            >
              {checking ? t('nodes.purity.deepCheck.checking') : t('nodes.purity.deepCheck.button')}
            </Button>
          )}
        </Stack>
      </Stack>

      {parsed ? (
        isV2 ? (
          renderV2Body()
        ) : (
          renderV1Body()
        )
      ) : loadingDetail ? (
        <Stack spacing={0.85} sx={{ mt: 1.25 }}>
          <LinearProgress sx={{ borderRadius: 1, height: 3 }} />
          <Stack direction="row" alignItems="center" spacing={0.75}>
            <CircularProgress size={13} />
            <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11.5 }}>
              {t('nodes.purity.panel.loadingDetail', isZh ? '正在加载多源 IP 纯净度详情...' : 'Loading IP purity details...')}
            </Typography>
          </Stack>
        </Stack>
      ) : (
        <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mt: 1, lineHeight: 1.5, fontSize: 11.5 }}>
          {t('nodes.purity.panel.emptyHint')}
        </Typography>
      )}
    </Box>
  );
}

PurityReportCard.propTypes = {
  node: PropTypes.object,
  report: PropTypes.oneOfType([PropTypes.string, PropTypes.object]),
  ip: PropTypes.string,
  defaultExpanded: PropTypes.bool,
  checking: PropTypes.bool,
  loadingDetail: PropTypes.bool,
  onDeepCheck: PropTypes.func,
  onOpenSettings: PropTypes.func,
  onCopy: PropTypes.func,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func])
};
