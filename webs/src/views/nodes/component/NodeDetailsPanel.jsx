import PropTypes from 'prop-types';
import { useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';

// material-ui
import { useTheme, alpha } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';
import Alert from '@mui/material/Alert';
import Avatar from '@mui/material/Avatar';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Dialog from '@mui/material/Dialog';
import Divider from '@mui/material/Divider';
import Drawer from '@mui/material/Drawer';
import IconButton from '@mui/material/IconButton';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import Zoom from '@mui/material/Zoom';

// icons
import CloseIcon from '@mui/icons-material/Close';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import DeleteIcon from '@mui/icons-material/Delete';
import EditIcon from '@mui/icons-material/Edit';
import TuneIcon from '@mui/icons-material/Tune';
import FolderIcon from '@mui/icons-material/Folder';
import SourceIcon from '@mui/icons-material/Source';
import RouterIcon from '@mui/icons-material/Router';
import FilterVintageIcon from '@mui/icons-material/FilterVintage';
import VpnLockIcon from '@mui/icons-material/VpnLock';
import PlayArrowIcon from '@mui/icons-material/PlayArrow';
import LockOpenIcon from '@mui/icons-material/LockOpen';
import VerifiedUserIcon from '@mui/icons-material/VerifiedUser';
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutline';
import ErrorOutlineIcon from '@mui/icons-material/ErrorOutline';
import TravelExploreIcon from '@mui/icons-material/TravelExplore';

import useResolvedColorScheme from 'hooks/useResolvedColorScheme';

// api
import { checkNodePurity } from 'api/nodes';

// utils
import {
  formatDateTime,
  formatPuritySourceLabel,
  getCountryDisplay,
  getDelayDisplay,
  getFraudScoreDisplay,
  getIpTypeDisplay,
  getNodeUnlockSummaryDisplay,
  getQualityStatusDisplay,
  getResidentialDisplay,
  getRiskScoreChipSx,
  getSpeedDisplay,
  parsePurityDetail,
  SCAMALYTICS_BLACKLIST_KEYS,
  SCAMALYTICS_PROXY_KEYS
} from '../utils';
import { resolveProtocolPresentationFromLink } from 'utils/protocolPresentation';
import { withAlpha } from 'utils/colorUtils';

// components
import PurityTierChip from './PurityTierChip';
import IpAttributeChip from './IpAttributeChip';
import {
  getNodeActionButtonSx,
  getNodeDialogPaperSx,
  getNodeIconButtonSx,
  getNodeStatusMetricSx,
  getNodeTagChipSx,
  getNodeThemeTokens
} from '../nodeTheme';

/**
 * 解析节点协议类型
 * 支持使用后端协议元数据或本地映射
 */
const getProtocolInfo = (link, protocolMeta) => {
  const presentation = resolveProtocolPresentationFromLink(link, protocolMeta);

  if (!link) {
    return { name: presentation.label, color: presentation.color, icon: <FilterVintageIcon fontSize="small" /> };
  }

  if (!presentation.value) {
    return { name: presentation.label, color: presentation.color, icon: <VpnLockIcon fontSize="small" /> };
  }

  return {
    name: presentation.label,
    color: presentation.color,
    icon: presentation.icon
  };
};

/**
 * 紧凑键值对单元（用于信息网格）
 */
const CompactMetaField = ({ label, value }) => (
  <Box sx={{ minWidth: 0 }}>
    <Typography variant="caption" color="text.secondary" sx={{ display: 'block', fontSize: 10.5, lineHeight: 1.3 }}>
      {label}
    </Typography>
    <Typography
      variant="body2"
      sx={{
        fontSize: 12,
        fontWeight: 500,
        color: value ? 'text.primary' : 'text.disabled',
        wordBreak: 'break-word',
        lineHeight: 1.4,
        mt: 0.15
      }}
    >
      {value || '-'}
    </Typography>
  </Box>
);

CompactMetaField.propTypes = {
  label: PropTypes.string.isRequired,
  value: PropTypes.node
};

/**
 * 节点详情面板组件（紧凑高密度仪表盘布局）
 */
export default function NodeDetailsPanel({
  open,
  node: propNode,
  tagColorMap,
  protocolMeta,
  onClose,
  onSpeedTest,
  onCopy,
  onEdit,
  onDelete,
  onIPClick,
  onNodeUpdate,
  showMessage,
  onOpenRawProtocol
}) {
  const { t } = useTranslation();
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down('sm'));
  const { isDark } = useResolvedColorScheme();
  const tokens = getNodeThemeTokens(theme, isDark);

  const [localNode, setLocalNode] = useState(propNode);
  const [purityChecking, setPurityChecking] = useState(false);
  const activeNodeIdRef = useRef(propNode?.ID ?? null);

  useEffect(() => {
    setLocalNode(propNode);
    setPurityChecking(false);
    activeNodeIdRef.current = propNode?.ID ?? null;
  }, [propNode]);

  const node = localNode || propNode;
  const purityDetail = useMemo(() => parsePurityDetail(node?.PurityDetail), [node?.PurityDetail]);

  if (!node) return null;

  const handleDeepPurityCheck = async () => {
    if (!node?.ID || purityChecking) return;
    const targetNodeId = node.ID;
    setPurityChecking(true);
    try {
      const res = await checkNodePurity({
        id: targetNodeId,
        includeScamalytics: true,
        force: true
      });
      if (activeNodeIdRef.current !== targetNodeId) {
        return;
      }
      const payload = res?.data || {};
      const updatedNode = payload.node || null;
      const report = payload.report || null;
      const siblingCount = Number(payload.siblingUpdatedCount || 0);

      const mergedNode = updatedNode
        ? { ...node, ...updatedNode }
        : report
          ? {
              ...node,
              PurityTier: report.tier ?? node.PurityTier,
              PurityScore: typeof report.score === 'number' ? report.score : node.PurityScore,
              PurityDetail: JSON.stringify(report),
              QualityStatus: 'success'
            }
          : node;

      setLocalNode(mergedNode);
      onNodeUpdate?.(mergedNode);

      const displayTier = mergedNode.PurityTier || report?.tier || '-';
      const displayScore =
        typeof mergedNode.PurityScore === 'number' && mergedNode.PurityScore >= 0
          ? Math.round(mergedNode.PurityScore)
          : typeof report?.score === 'number'
            ? Math.round(report.score)
            : '-';

      if (siblingCount > 1) {
        showMessage?.(
          t('nodes.purity.deepCheck.successWithSiblings', {
            tier: displayTier,
            score: displayScore,
            count: siblingCount
          }),
          'success'
        );
      } else {
        showMessage?.(
          t('nodes.purity.deepCheck.success', {
            tier: displayTier,
            score: displayScore
          }),
          'success'
        );
      }
    } catch (error) {
      if (activeNodeIdRef.current === targetNodeId) {
        console.error('Deep purity check failed:', error);
        showMessage?.(error?.message || t('nodes.purity.deepCheck.failed'), 'error');
      }
    } finally {
      if (activeNodeIdRef.current === targetNodeId) {
        setPurityChecking(false);
      }
    }
  };

  const puritySources = Array.isArray(purityDetail?.sources) ? purityDetail.sources.filter(Boolean) : [];
  const scamalyticsData = purityDetail?.scamalytics || null;
  const hasScamalyticsMetrics =
    Boolean(scamalyticsData) &&
    (typeof scamalyticsData.score === 'number' ||
      Boolean(scamalyticsData.blacklists && Object.keys(scamalyticsData.blacklists).length > 0) ||
      Boolean(scamalyticsData.proxies && Object.keys(scamalyticsData.proxies).length > 0));

  const blacklistEntries = (() => {
    const rawMap = scamalyticsData?.blacklists && typeof scamalyticsData.blacklists === 'object' ? scamalyticsData.blacklists : null;
    if (!rawMap) return [];
    const extraKeys = Object.keys(rawMap).filter((k) => !SCAMALYTICS_BLACKLIST_KEYS.includes(k));
    return [...SCAMALYTICS_BLACKLIST_KEYS, ...extraKeys].map((name) => ({
      name,
      listed: Boolean(rawMap[name])
    }));
  })();

  const proxyEntries = (() => {
    const rawMap = scamalyticsData?.proxies && typeof scamalyticsData.proxies === 'object' ? scamalyticsData.proxies : null;
    if (!rawMap) return [];
    const extraKeys = Object.keys(rawMap).filter((k) => !SCAMALYTICS_PROXY_KEYS.includes(k));
    return [...SCAMALYTICS_PROXY_KEYS, ...extraKeys].map((name) => ({
      name,
      flagged: Boolean(rawMap[name])
    }));
  })();

  const ipqueryRiskFlags = (() => {
    const ipq = purityDetail?.ipquery;
    if (!ipq) return [];
    const flags = [];
    if (ipq.isDatacenter) flags.push({ key: 'datacenter', label: t('nodes.purity.sources.flags.datacenter'), severity: 'warning' });
    if (ipq.isVpn) flags.push({ key: 'vpn', label: t('nodes.purity.sources.flags.vpn'), severity: 'error' });
    if (ipq.isProxy) flags.push({ key: 'proxy', label: t('nodes.purity.sources.flags.proxy'), severity: 'error' });
    if (ipq.isTor) flags.push({ key: 'tor', label: t('nodes.purity.sources.flags.tor'), severity: 'error' });
    if (ipq.isMobile) flags.push({ key: 'mobile', label: t('nodes.purity.sources.flags.mobile'), severity: 'info' });
    return flags;
  })();

  const successTint = isDark ? '#4ade80' : '#15803d';
  const dangerTint = isDark ? '#f87171' : '#dc2626';
  const warningTint = isDark ? '#fbbf24' : '#d97706';

  const delayDisplay = getDelayDisplay(node.DelayTime, node.DelayStatus);
  const speedDisplay = getSpeedDisplay(node.Speed, node.SpeedStatus);
  const countryDisplay = getCountryDisplay(node.LinkCountry, { unknownLabel: t('common.unknown') });
  const protocolInfo = getProtocolInfo(node.Link, protocolMeta);
  const ipTypeDisplay = getIpTypeDisplay(node.IsBroadcast, node.QualityStatus, node.QualityFamily);
  const residentialDisplay = getResidentialDisplay(node.IsResidential, node.QualityStatus, node.QualityFamily);
  const fraudScoreDisplay = getFraudScoreDisplay(node.FraudScore, node.QualityStatus, node.QualityFamily);
  const qualityStatusDisplay = getQualityStatusDisplay(node.QualityStatus, node.QualityFamily);
  const unlockDisplay = getNodeUnlockSummaryDisplay(node, { limit: 99 });
  const effectiveName = node.EffectiveName || node.Name || node.LinkName;
  const usesRemarkName = (node.NameMode || 'link') === 'remark';
  const nameModeHint = usesRemarkName && node.LinkName ? t('nodes.details.nameHints.original', { name: node.LinkName }) : '';
  const remarkHint =
    !usesRemarkName && node.Name && node.Name !== effectiveName ? t('nodes.details.nameHints.remark', { name: node.Name }) : '';
  const sourceLabel = node.Source === 'manual' ? t('nodes.details.values.manualAdd') : node.Source || '';
  const tagList = node.Tags
    ? node.Tags.split(',')
        .map((tag) => tag.trim())
        .filter(Boolean)
    : [];

  const delayStyles = getNodeStatusMetricSx(tokens, delayDisplay.color);
  const speedStyles = getNodeStatusMetricSx(tokens, speedDisplay.color);
  const qualitySucceeded = node.QualityStatus === 'success';
  const ipAttrHeadline = qualitySucceeded ? `${ipTypeDisplay.label} · ${residentialDisplay.label}` : qualityStatusDisplay.label;
  const ipAttrSubline = qualitySucceeded
    ? `${t('nodes.details.labels.fraudScore')} ${fraudScoreDisplay.detailLabel || fraudScoreDisplay.label}`
    : qualityStatusDisplay.tooltip || '-';
  const fraudAccentColor = isDark
    ? fraudScoreDisplay.darkAccentColor || tokens.secondaryText
    : fraudScoreDisplay.accentColor || tokens.secondaryText;

  // 顶部第 3 格「IP 属性」卡片底纹与边框语义联动
  const ipAttrCardSx = (() => {
    if (!qualitySucceeded) {
      return {
        bgcolor: tokens.nestedPanelSurface,
        borderColor: tokens.softBorder
      };
    }
    if (typeof node.FraudScore === 'number' && node.FraudScore >= 70) {
      return {
        bgcolor: isDark ? 'rgba(248, 113, 113, 0.13)' : 'rgba(239, 68, 68, 0.08)',
        borderColor: isDark ? 'rgba(248, 113, 113, 0.36)' : 'rgba(239, 68, 68, 0.28)'
      };
    }
    if (!node.IsBroadcast && node.IsResidential) {
      return {
        background: isDark
          ? 'linear-gradient(135deg, rgba(45, 212, 191, 0.13) 0%, rgba(167, 139, 250, 0.16) 100%)'
          : 'linear-gradient(135deg, rgba(13, 148, 136, 0.08) 0%, rgba(124, 58, 237, 0.09) 100%)',
        borderColor: isDark ? 'rgba(167, 139, 250, 0.42)' : 'rgba(124, 58, 237, 0.28)'
      };
    }
    if (!node.IsBroadcast) {
      return {
        bgcolor: isDark ? 'rgba(45, 212, 191, 0.12)' : 'rgba(13, 148, 136, 0.08)',
        borderColor: isDark ? 'rgba(45, 212, 191, 0.34)' : 'rgba(13, 148, 136, 0.26)'
      };
    }
    return {
      bgcolor: isDark ? 'rgba(251, 191, 36, 0.12)' : 'rgba(217, 119, 6, 0.08)',
      borderColor: isDark ? 'rgba(251, 191, 36, 0.34)' : 'rgba(217, 119, 6, 0.26)'
    };
  })();

  // L1 / L2 多源分卡列表（用于在桌面端自适应 1/2/3 列并排展示）
  const baseSourceCards = [];
  if (purityDetail?.ippure) {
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
              {typeof purityDetail.ippure.fraudScore === 'number' && (
                <Chip
                  size="small"
                  variant="outlined"
                  label={t('nodes.purity.sources.fraudScore', { score: purityDetail.ippure.fraudScore })}
                  sx={[getFraudScoreDisplay(purityDetail.ippure.fraudScore, 'success').sx, { height: 20, fontSize: 10.5 }]}
                />
              )}
            </Stack>
            <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
              <IpAttributeChip
                kind={purityDetail.ippure.isResidential ? 'residential' : 'datacenter'}
                label={
                  purityDetail.ippure.isResidential
                    ? t('nodeConditions.residential.residential')
                    : t('nodeConditions.residential.datacenter')
                }
                compact
              />
              <IpAttributeChip
                kind={purityDetail.ippure.isBroadcast ? 'broadcast' : 'native'}
                label={purityDetail.ippure.isBroadcast ? t('nodeConditions.ipType.broadcast') : t('nodeConditions.ipType.native')}
                compact
              />
            </Stack>
          </Stack>
        </Box>
      )
    });
  }

  if (purityDetail?.ipquery) {
    const ipqOrgText = [purityDetail.ipquery.isp, purityDetail.ipquery.org, purityDetail.ipquery.asn].filter(Boolean).join(' · ');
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
              {typeof purityDetail.ipquery.riskScore === 'number' && (
                <Chip
                  size="small"
                  variant="outlined"
                  label={t('nodes.purity.sources.riskScore', { score: purityDetail.ipquery.riskScore })}
                  sx={[getRiskScoreChipSx(purityDetail.ipquery.riskScore), { height: 20, fontSize: 10.5 }]}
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

  if (purityDetail?.proxycheck) {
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
              {typeof purityDetail.proxycheck.risk === 'number' && (
                <Chip
                  size="small"
                  variant="outlined"
                  label={t('nodes.purity.sources.riskScore', { score: purityDetail.proxycheck.risk })}
                  sx={[getRiskScoreChipSx(purityDetail.proxycheck.risk), { height: 20, fontSize: 10.5 }]}
                />
              )}
            </Stack>
            <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
              <Chip
                size="small"
                variant="outlined"
                color={purityDetail.proxycheck.isProxy ? 'error' : 'success'}
                label={purityDetail.proxycheck.isProxy ? t('nodes.purity.sources.proxyDetected') : t('nodes.purity.sources.proxyClean')}
                sx={{ height: 20, fontSize: 10.5 }}
              />
              {purityDetail.proxycheck.type && (
                <Chip size="small" variant="outlined" label={purityDetail.proxycheck.type} sx={{ height: 20, fontSize: 10.5 }} />
              )}
            </Stack>
            {purityDetail.proxycheck.provider && (
              <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10.5, lineHeight: 1.35, wordBreak: 'break-word' }}>
                {t('nodes.purity.sources.provider', { provider: purityDetail.proxycheck.provider })}
              </Typography>
            )}
          </Stack>
        </Box>
      )
    });
  }

  // Common content to be reused in both Dialog and Drawer
  const NodeContent = (
    <>
      {/* 顶部紧凑单行 Header + 4格单行核心指标条 */}
      <Box
        sx={{
          position: 'relative',
          bgcolor: tokens.mutedPanelSurface,
          pt: isMobile ? 1.25 : 1.75,
          pb: 1.5,
          px: isMobile ? 2 : 2.5,
          borderBottom: '1px solid',
          borderColor: tokens.panelBorder,
          flexShrink: 0,
          '&::after': {
            content: '""',
            position: 'absolute',
            left: 0,
            right: 0,
            top: 0,
            height: 3,
            bgcolor: protocolInfo.color
          }
        }}
      >
        {isMobile && (
          <Box
            sx={{
              width: 36,
              height: 4,
              bgcolor: 'divider',
              borderRadius: 2,
              mx: 'auto',
              mb: 1,
              opacity: 0.6
            }}
          />
        )}

        {/* 单行横向 Header */}
        <Stack direction="row" alignItems="flex-start" spacing={1.5}>
          <Avatar
            variant="rounded"
            sx={{
              width: 42,
              height: 42,
              borderRadius: 2,
              bgcolor: protocolInfo.color,
              color: theme.palette.common.white,
              fontSize: 20,
              fontWeight: 700,
              flexShrink: 0,
              boxShadow: `0 4px 12px ${alpha(protocolInfo.color, isDark ? 0.34 : 0.24)}`
            }}
          >
            {protocolInfo.icon}
          </Avatar>

          <Box sx={{ flex: 1, minWidth: 0 }}>
            <Tooltip title={effectiveName || ''} arrow enterDelay={300}>
              <Typography
                variant="subtitle1"
                fontWeight={700}
                sx={{
                  fontSize: isMobile ? 15 : 16,
                  lineHeight: 1.25,
                  wordBreak: 'break-word',
                  display: '-webkit-box',
                  WebkitLineClamp: 2,
                  WebkitBoxOrient: 'vertical',
                  overflow: 'hidden',
                  pr: 1
                }}
              >
                {effectiveName}
              </Typography>
            </Tooltip>

            <Stack direction="row" alignItems="center" spacing={0.6} flexWrap="wrap" useFlexGap sx={{ mt: 0.5 }}>
              <Chip
                label={protocolInfo.name}
                size="small"
                sx={{
                  height: 20,
                  fontSize: 10.5,
                  fontWeight: 700,
                  bgcolor: withAlpha(protocolInfo.color, isDark ? 0.2 : 0.12),
                  color: protocolInfo.color,
                  border: '1px solid',
                  borderColor: withAlpha(protocolInfo.color, isDark ? 0.36 : 0.24),
                  '& .MuiChip-label': { px: 0.85 }
                }}
              />
              <PurityTierChip node={node} compact />
              {node.Group && (
                <Chip
                  label={node.Group}
                  size="small"
                  variant="outlined"
                  sx={{
                    height: 20,
                    fontSize: 10.5,
                    color: 'text.secondary',
                    borderColor: tokens.softBorder,
                    '& .MuiChip-label': { px: 0.8 }
                  }}
                />
              )}
              {sourceLabel && (
                <Chip
                  label={sourceLabel}
                  size="small"
                  variant="outlined"
                  sx={{
                    height: 20,
                    fontSize: 10.5,
                    color: 'text.secondary',
                    borderColor: tokens.softBorder,
                    '& .MuiChip-label': { px: 0.8 }
                  }}
                />
              )}
              <Typography variant="caption" sx={{ color: tokens.secondaryText, fontSize: 11, lineHeight: 1.3 }}>
                {usesRemarkName ? t('nodes.details.currentRemarkName') : t('nodes.details.currentOriginalName')}
                {nameModeHint || remarkHint}
              </Typography>
            </Stack>
          </Box>

          <IconButton
            size="small"
            onClick={onClose}
            sx={{
              width: 32,
              height: 32,
              borderRadius: 1.75,
              flexShrink: 0,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.text.secondary)
            }}
          >
            <CloseIcon fontSize="small" />
          </IconButton>
        </Stack>

        {/* 4 格单行核心指标条（移动端 2x2，桌面端 1x4） */}
        <Box
          sx={{
            mt: 1.5,
            display: 'grid',
            gridTemplateColumns: { xs: 'repeat(2, minmax(0, 1fr))', sm: 'repeat(4, minmax(0, 1fr))' },
            gap: 1
          }}
        >
          {/* 1. 延迟 */}
          <Tooltip title={node.LatencyCheckAt ? `${t('nodes.details.metrics.delay')}: ${node.LatencyCheckAt}` : ''} arrow enterDelay={250}>
            <Box
              sx={{
                px: 1.25,
                py: 0.85,
                borderRadius: 2,
                bgcolor: delayStyles.bg,
                border: '1px solid',
                borderColor: delayStyles.border,
                minWidth: 0
              }}
            >
              <Typography
                variant="caption"
                fontWeight={600}
                sx={{ color: delayStyles.color, opacity: 0.88, fontSize: 10.5, display: 'block' }}
              >
                {t('nodes.details.metrics.delay')}
              </Typography>
              <Typography variant="subtitle1" fontWeight={800} sx={{ color: delayStyles.color, fontSize: 16, lineHeight: 1.25, mt: 0.1 }}>
                {node.DelayTime > 0 ? node.DelayTime : '-'}
                <Typography component="span" variant="caption" sx={{ ml: 0.35, opacity: 0.8, fontSize: 10.5 }}>
                  ms
                </Typography>
              </Typography>
              <Typography
                variant="caption"
                noWrap
                sx={{ color: 'text.secondary', opacity: 0.78, display: 'block', fontSize: 10, lineHeight: 1.25, mt: 0.15 }}
              >
                {node.LatencyCheckAt || '-'}
              </Typography>
            </Box>
          </Tooltip>

          {/* 2. 速度 */}
          <Tooltip title={node.SpeedCheckAt ? `${t('nodes.details.metrics.speed')}: ${node.SpeedCheckAt}` : ''} arrow enterDelay={250}>
            <Box
              sx={{
                px: 1.25,
                py: 0.85,
                borderRadius: 2,
                bgcolor: speedStyles.bg,
                border: '1px solid',
                borderColor: speedStyles.border,
                minWidth: 0
              }}
            >
              <Typography
                variant="caption"
                fontWeight={600}
                sx={{ color: speedStyles.color, opacity: 0.88, fontSize: 10.5, display: 'block' }}
              >
                {t('nodes.details.metrics.speed')}
              </Typography>
              <Typography variant="subtitle1" fontWeight={800} sx={{ color: speedStyles.color, fontSize: 16, lineHeight: 1.25, mt: 0.1 }}>
                {node.Speed > 0 ? node.Speed.toFixed(1) : '-'}
                <Typography component="span" variant="caption" sx={{ ml: 0.35, opacity: 0.8, fontSize: 10.5 }}>
                  MB/s
                </Typography>
              </Typography>
              <Typography
                variant="caption"
                noWrap
                sx={{ color: 'text.secondary', opacity: 0.78, display: 'block', fontSize: 10, lineHeight: 1.25, mt: 0.15 }}
              >
                {node.SpeedCheckAt || '-'}
              </Typography>
            </Box>
          </Tooltip>

          {/* 3. IP 属性 + 欺诈分 */}
          <Tooltip title={`${ipAttrHeadline} · ${ipAttrSubline}`} arrow enterDelay={250}>
            <Box
              sx={{
                px: 1.15,
                py: 0.85,
                borderRadius: 2,
                border: '1px solid',
                minWidth: 0,
                ...ipAttrCardSx
              }}
            >
              <Typography variant="caption" color="text.secondary" fontWeight={600} sx={{ fontSize: 10.5, display: 'block' }}>
                {t('nodes.details.metrics.ipAttr')}
              </Typography>
              {qualitySucceeded ? (
                <>
                  <Stack direction="row" spacing={0.45} flexWrap="wrap" useFlexGap sx={{ mt: 0.35 }}>
                    <IpAttributeChip
                      kind={ipTypeDisplay.kind}
                      label={ipTypeDisplay.label}
                      compact
                      sx={{
                        height: 19,
                        fontSize: 10,
                        '& .MuiChip-icon': { ml: 0.45, mr: -0.4 },
                        '& .MuiChip-label': { px: 0.55 }
                      }}
                    />
                    <IpAttributeChip
                      kind={residentialDisplay.kind}
                      label={residentialDisplay.label}
                      compact
                      sx={{
                        height: 19,
                        fontSize: 10,
                        '& .MuiChip-icon': { ml: 0.45, mr: -0.4 },
                        '& .MuiChip-label': { px: 0.55 }
                      }}
                    />
                  </Stack>
                  <Stack direction="row" alignItems="center" spacing={0.55} sx={{ mt: 0.4, minWidth: 0 }}>
                    <Box
                      component="span"
                      sx={{
                        width: 6,
                        height: 6,
                        borderRadius: '50%',
                        bgcolor: fraudAccentColor,
                        boxShadow: `0 0 0 2px ${withAlpha(fraudAccentColor, isDark ? 0.25 : 0.16)}`,
                        flexShrink: 0
                      }}
                    />
                    <Typography
                      variant="caption"
                      noWrap
                      sx={{
                        color: fraudAccentColor,
                        fontWeight: 700,
                        display: 'block',
                        fontSize: 10.5,
                        lineHeight: 1.25
                      }}
                    >
                      {ipAttrSubline}
                    </Typography>
                  </Stack>
                </>
              ) : (
                <>
                  <Box sx={{ mt: 0.35 }}>
                    <Chip
                      label={qualityStatusDisplay.label}
                      color={qualityStatusDisplay.color}
                      variant={qualityStatusDisplay.variant}
                      size="small"
                      sx={{ height: 19, fontSize: 10 }}
                    />
                  </Box>
                  <Typography
                    variant="caption"
                    noWrap
                    sx={{ color: 'text.secondary', display: 'block', fontSize: 10, lineHeight: 1.25, mt: 0.35 }}
                  >
                    {ipAttrSubline}
                  </Typography>
                </>
              )}
            </Box>
          </Tooltip>

          {/* 4. 落地 IP & 地区 */}
          <Box
            sx={{
              px: 1.25,
              py: 0.85,
              borderRadius: 2,
              bgcolor: tokens.nestedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder,
              minWidth: 0
            }}
          >
            <Typography variant="caption" color="text.secondary" fontWeight={600} sx={{ fontSize: 10.5, display: 'block' }}>
              {t('nodes.details.metrics.landing')}
            </Typography>
            <Typography variant="body2" fontWeight={700} noWrap sx={{ fontSize: 12.5, lineHeight: 1.4, mt: 0.2, color: 'text.primary' }}>
              {countryDisplay.text}
            </Typography>
            {node.LandingIP ? (
              <Tooltip title={t('nodes.details.viewIpDetails')} arrow enterDelay={200}>
                <Typography
                  variant="caption"
                  noWrap
                  onClick={() => onIPClick && onIPClick(node.LandingIP)}
                  sx={{
                    display: 'block',
                    fontSize: 10.5,
                    fontFamily: 'monospace',
                    fontWeight: 600,
                    color: 'primary.main',
                    cursor: onIPClick ? 'pointer' : 'default',
                    lineHeight: 1.25,
                    mt: 0.15,
                    '&:hover': onIPClick ? { textDecoration: 'underline' } : {}
                  }}
                >
                  {node.LandingIP}
                </Typography>
              </Tooltip>
            ) : (
              <Typography variant="caption" color="text.disabled" sx={{ display: 'block', fontSize: 10.5, lineHeight: 1.25, mt: 0.15 }}>
                -
              </Typography>
            )}
          </Box>
        </Box>
      </Box>

      {/* 滚动详情主体区：纯净度卡片置顶 + 双列紧凑网格 */}
      <Box sx={{ flex: 1, overflowY: 'auto', px: isMobile ? 2 : 2.5, py: 1.75, bgcolor: tokens.dialogSurface }}>
        {/* 第一区块：多源 IP 纯净度深度诊断与按需体检卡片（首屏立即可见） */}
        <Box
          sx={{
            p: 1.5,
            borderRadius: 2.5,
            bgcolor: tokens.mutedPanelSurface,
            border: '1px solid',
            borderColor: tokens.panelBorder
          }}
        >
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
                <Typography variant="subtitle2" fontWeight={700} sx={{ fontSize: 13.5, lineHeight: 1.2 }}>
                  {t('nodes.purity.panel.title')}
                </Typography>
                <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11 }}>
                  {t('nodes.purity.panel.subtitle')}
                </Typography>
              </Box>
            </Stack>

            <Stack direction="row" alignItems="center" spacing={0.75}>
              <PurityTierChip node={node} size="small" />
              <Button
                size="small"
                variant="contained"
                color="primary"
                disabled={purityChecking}
                onClick={handleDeepPurityCheck}
                startIcon={purityChecking ? <CircularProgress size={13} color="inherit" /> : <TravelExploreIcon sx={{ fontSize: 15 }} />}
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
                {purityChecking ? t('nodes.purity.deepCheck.checking') : t('nodes.purity.deepCheck.button')}
              </Button>
            </Stack>
          </Stack>

          {purityDetail ? (
            <Stack spacing={1.25} sx={{ mt: 1.25 }}>
              {/* 综合评分、聚合源与缓存状态条 */}
              <Stack direction="row" spacing={0.6} flexWrap="wrap" useFlexGap alignItems="center">
                {typeof purityDetail.score === 'number' && purityDetail.score >= 0 && (
                  <Chip
                    size="small"
                    variant="outlined"
                    label={t('nodes.purity.panel.compositeScore', { score: Math.round(purityDetail.score) })}
                    sx={{ fontWeight: 600, height: 21, fontSize: 11 }}
                  />
                )}
                {typeof purityDetail.rawScore === 'number' &&
                  typeof purityDetail.score === 'number' &&
                  Math.round(purityDetail.rawScore) !== Math.round(purityDetail.score) && (
                    <Chip
                      size="small"
                      variant="outlined"
                      label={t('nodes.purity.panel.rawScore', { score: Math.round(purityDetail.rawScore) })}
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
                {purityDetail.fromCache && (
                  <Chip
                    size="small"
                    label={t('nodes.purity.panel.fromCacheBadge')}
                    color="info"
                    variant="outlined"
                    sx={{ height: 21, fontSize: 11 }}
                  />
                )}
                {purityDetail.checkedAt && (
                  <Typography variant="caption" color="text.secondary" sx={{ ml: 'auto', fontSize: 11 }}>
                    {t('nodes.purity.panel.checkedAt', { time: formatDateTime(purityDetail.checkedAt) })}
                  </Typography>
                )}
              </Stack>

              {purityDetail.scamalyticsSkipped && (
                <Alert severity="info" variant="outlined" sx={{ py: 0.25, borderRadius: 1.75, '& .MuiAlert-message': { fontSize: 11.5 } }}>
                  {t('nodes.purity.panel.scamalyticsSkipped')}
                  {purityDetail.scamalyticsReason ? ` (${purityDetail.scamalyticsReason})` : ''}
                </Alert>
              )}

              {(baseSourceCards.length > 0 || hasScamalyticsMetrics) && <Divider sx={{ borderStyle: 'dashed' }} />}

              {/* L1/L2 多源紧凑并排网格（桌面端最多 3 列，移动端单列） */}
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

              {/* Scamalytics 四源深度报告（全宽紧凑，黑名单与代理风险桌面端双列） */}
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
          ) : (
            <Typography variant="caption" color="text.secondary" display="block" sx={{ mt: 1, lineHeight: 1.55 }}>
              {t('nodes.purity.panel.emptyHint')}
            </Typography>
          )}
        </Box>

        {/* 第二区块：双列紧凑信息网格（名称对照 + 归属与链路） */}
        <Box
          sx={{
            mt: 1.5,
            display: 'grid',
            gridTemplateColumns: { xs: '1fr', sm: 'repeat(2, minmax(0, 1fr))' },
            gap: 1.25
          }}
        >
          {/* 名称对照卡片 */}
          <Box
            sx={{
              p: 1.25,
              borderRadius: 2,
              bgcolor: tokens.mutedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder,
              minWidth: 0
            }}
          >
            <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.9 }}>
              <RouterIcon sx={{ fontSize: 15, color: 'primary.main' }} />
              <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 12 }}>
                {t('nodes.details.nameSettings.title')}
              </Typography>
            </Stack>
            <Stack spacing={0.45}>
              <Typography variant="body2" sx={{ fontSize: 12, wordBreak: 'break-word', fontWeight: 600, lineHeight: 1.4 }}>
                {t('nodes.details.nameSettings.effectiveName', { name: effectiveName || '-' })}
              </Typography>
              <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, wordBreak: 'break-word', lineHeight: 1.4 }}>
                {t('nodes.details.nameSettings.originalName', { name: node.LinkName || '-' })}
              </Typography>
              <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, wordBreak: 'break-word', lineHeight: 1.4 }}>
                {t('nodes.details.nameSettings.remarkName', { name: node.Name || '-' })}
              </Typography>
            </Stack>
          </Box>

          {/* 节点归属与链路卡片 */}
          <Box
            sx={{
              p: 1.25,
              borderRadius: 2,
              bgcolor: tokens.mutedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder,
              minWidth: 0
            }}
          >
            <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.9 }}>
              <SourceIcon sx={{ fontSize: 15, color: 'primary.main' }} />
              <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 12 }}>
                {t('nodes.details.sections.ownership')}
              </Typography>
            </Stack>
            <Box
              sx={{
                display: 'grid',
                gridTemplateColumns: 'repeat(2, minmax(0, 1fr))',
                columnGap: 1.25,
                rowGap: 0.75
              }}
            >
              <CompactMetaField label={t('nodes.details.labels.source')} value={sourceLabel} />
              <CompactMetaField label={t('nodes.details.labels.group')} value={node.Group} />
              <CompactMetaField label={t('nodes.details.labels.dialerProxy')} value={node.DialerProxyName} />
              <CompactMetaField label={t('nodes.details.labels.qualityStatus')} value={qualityStatusDisplay.label} />
              <CompactMetaField label={t('nodes.details.labels.updatedAt')} value={formatDateTime(node.UpdatedAt)} />
              {node.QualityCheckAt && (
                <CompactMetaField label={t('nodes.details.labels.qualityCheckAt')} value={formatDateTime(node.QualityCheckAt)} />
              )}
            </Box>
          </Box>
        </Box>

        {/* 标签紧凑横向区块 */}
        {tagList.length > 0 && (
          <Box
            sx={{
              mt: 1.25,
              p: 1.25,
              borderRadius: 2,
              bgcolor: tokens.mutedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder
            }}
          >
            <Stack direction="row" alignItems="center" spacing={0.75} sx={{ mb: 0.8 }}>
              <FolderIcon sx={{ fontSize: 15, color: 'secondary.main' }} />
              <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 12 }}>
                {t('nodes.details.labels.tags')}
              </Typography>
            </Stack>
            <Stack direction="row" flexWrap="wrap" gap={0.65} useFlexGap>
              {tagList.map((tag, idx) => (
                <Chip
                  key={`${tag}-${idx}`}
                  label={tag}
                  size="small"
                  sx={{
                    fontSize: 11,
                    height: 22,
                    ...getNodeTagChipSx(theme, tokens, tagColorMap?.[tag] || theme.palette.primary.main)
                  }}
                />
              ))}
            </Stack>
          </Box>
        )}

        {/* 流媒体 / AI 解锁紧凑区块 */}
        {unlockDisplay && (
          <Box
            sx={{
              mt: 1.25,
              p: 1.25,
              borderRadius: 2,
              bgcolor: tokens.mutedPanelSurface,
              border: '1px solid',
              borderColor: tokens.softBorder
            }}
          >
            <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} sx={{ mb: 0.8 }}>
              <Stack direction="row" alignItems="center" spacing={0.75}>
                <LockOpenIcon sx={{ fontSize: 15, color: 'info.main' }} />
                <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 12 }}>
                  {t('nodes.details.unlockCheck')}
                </Typography>
              </Stack>
              {unlockDisplay.checkedAt && (
                <Typography variant="caption" color="text.secondary" sx={{ fontSize: 10.5 }}>
                  {t('nodes.details.recentCheck', { time: formatDateTime(unlockDisplay.checkedAt) })}
                </Typography>
              )}
            </Stack>

            {unlockDisplay.items.length > 0 ? (
              <Stack spacing={0.8}>
                <Stack direction="row" flexWrap="wrap" gap={0.65} useFlexGap>
                  {unlockDisplay.items.map((item) => (
                    <Chip
                      key={`unlock-detail-${item.provider}`}
                      label={`${item.providerLabel} · ${item.statusLabel}${item.region ? ` · ${item.region}` : ''}`}
                      size="small"
                      color={item.color}
                      variant={item.variant}
                      sx={{ fontSize: 11, height: 22, borderRadius: 1.5 }}
                    />
                  ))}
                </Stack>
                {unlockDisplay.items.some((item) => item.reason || item.detail) && (
                  <Stack spacing={0.45}>
                    {unlockDisplay.items
                      .filter((item) => item.reason || item.detail)
                      .map((item) => (
                        <Typography
                          key={`unlock-reason-${item.provider}`}
                          variant="caption"
                          color="text.secondary"
                          display="block"
                          sx={{
                            fontSize: 11,
                            lineHeight: 1.5,
                            whiteSpace: 'pre-wrap',
                            wordBreak: 'break-word',
                            overflowWrap: 'anywhere'
                          }}
                        >
                          <Box component="span" sx={{ color: 'text.primary', fontWeight: 700 }}>
                            {item.providerLabel}：
                          </Box>
                          {[item.reason, item.detail].filter(Boolean).join(' · ')}
                        </Typography>
                      ))}
                  </Stack>
                )}
              </Stack>
            ) : (
              <Typography variant="caption" color="text.disabled">
                {t('nodes.details.noUnlockResults')}
              </Typography>
            )}
          </Box>
        )}
      </Box>
    </>
  );

  // 精致精简底部操作栏（高度 38px）
  const ActionBar = (
    <Box
      sx={{
        px: isMobile ? 2 : 2.5,
        py: 1.25,
        pb: isMobile ? 2 : 1.25,
        bgcolor: tokens.mutedPanelSurface,
        borderTop: '1px solid',
        borderColor: tokens.panelBorder,
        display: 'flex',
        alignItems: 'center',
        gap: 1.25,
        flexShrink: 0,
        zIndex: 10
      }}
    >
      <Button
        variant="contained"
        color="primary"
        startIcon={<PlayArrowIcon fontSize="small" />}
        onClick={() => {
          onSpeedTest(node);
          onClose();
        }}
        fullWidth
        sx={{
          ...getNodeActionButtonSx(theme, tokens, tokens.palette.primary.main, { variant: 'solid' }),
          borderRadius: 2,
          height: 38,
          fontWeight: 700,
          fontSize: 13.5,
          textTransform: 'none'
        }}
      >
        {t('nodes.details.actions.runNow')}
      </Button>

      <Stack direction="row" spacing={0.75} sx={{ flexShrink: 0 }}>
        <Tooltip title={t('nodes.details.actions.copyLink')}>
          <IconButton
            size="small"
            onClick={() => onCopy(node.Link)}
            color="primary"
            sx={{
              borderRadius: 2,
              width: 38,
              height: 38,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.primary.main)
            }}
          >
            <ContentCopyIcon fontSize="small" />
          </IconButton>
        </Tooltip>

        <Tooltip title={t('nodes.details.actions.editProtocol')}>
          <IconButton
            size="small"
            onClick={() => {
              onOpenRawProtocol?.(node);
            }}
            color="warning"
            sx={{
              borderRadius: 2,
              width: 38,
              height: 38,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.warning.main)
            }}
          >
            <TuneIcon fontSize="small" />
          </IconButton>
        </Tooltip>

        <Tooltip title={t('nodes.details.actions.edit')}>
          <IconButton
            size="small"
            onClick={() => {
              onEdit(node);
              onClose();
            }}
            color="info"
            sx={{
              borderRadius: 2,
              width: 38,
              height: 38,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.info.main)
            }}
          >
            <EditIcon fontSize="small" />
          </IconButton>
        </Tooltip>

        <Tooltip title={t('nodes.details.actions.delete')}>
          <IconButton
            size="small"
            onClick={() => {
              onDelete(node);
              onClose();
            }}
            color="error"
            sx={{
              borderRadius: 2,
              width: 38,
              height: 38,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.error.main)
            }}
          >
            <DeleteIcon fontSize="small" />
          </IconButton>
        </Tooltip>
      </Stack>
    </Box>
  );

  return (
    <>
      {isMobile ? (
        <Drawer
          anchor="bottom"
          open={open}
          onClose={onClose}
          PaperProps={{
            sx: {
              borderTopLeftRadius: 20,
              borderTopRightRadius: 20,
              maxHeight: '88vh',
              overflow: 'hidden',
              display: 'flex',
              flexDirection: 'column',
              bgcolor: tokens.dialogSurface,
              backgroundImage: tokens.dialogSurfaceGradient,
              borderTop: '1px solid',
              borderColor: tokens.panelBorder
            }
          }}
        >
          {NodeContent}
          {ActionBar}
        </Drawer>
      ) : (
        <Dialog
          open={open}
          onClose={onClose}
          maxWidth="md"
          fullWidth
          TransitionComponent={Zoom}
          PaperProps={{
            sx: {
              ...getNodeDialogPaperSx(theme, tokens, protocolInfo.color || tokens.palette.primary.main),
              borderRadius: 3,
              maxWidth: 740,
              display: 'flex',
              flexDirection: 'column',
              maxHeight: '88vh'
            }
          }}
        >
          {NodeContent}
          {ActionBar}
        </Dialog>
      )}
    </>
  );
}

NodeDetailsPanel.propTypes = {
  open: PropTypes.bool.isRequired,
  node: PropTypes.object,
  tagColorMap: PropTypes.object,
  protocolMeta: PropTypes.array, // 协议元数据列表（从后端获取）
  onClose: PropTypes.func.isRequired,
  onSpeedTest: PropTypes.func.isRequired,
  onCopy: PropTypes.func.isRequired,
  onEdit: PropTypes.func.isRequired,
  onDelete: PropTypes.func.isRequired,
  onIPClick: PropTypes.func,
  onNodeUpdate: PropTypes.func, // 节点更新后的回调
  showMessage: PropTypes.func, // 消息提示函数
  onOpenRawProtocol: PropTypes.func // 打开原始协议对话框
};
