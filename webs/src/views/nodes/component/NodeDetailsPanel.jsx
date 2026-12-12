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
import Divider from '@mui/material/Divider';

import Drawer from '@mui/material/Drawer';
import IconButton from '@mui/material/IconButton';
import List from '@mui/material/List';
import ListItem from '@mui/material/ListItem';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

// icons
import CloseIcon from '@mui/icons-material/Close';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import DeleteIcon from '@mui/icons-material/Delete';
import EditIcon from '@mui/icons-material/Edit';
import TuneIcon from '@mui/icons-material/Tune';
import AccessTimeIcon from '@mui/icons-material/AccessTime';
import PublicIcon from '@mui/icons-material/Public';
import FolderIcon from '@mui/icons-material/Folder';
import SourceIcon from '@mui/icons-material/Source';
import LinkIcon from '@mui/icons-material/Link';
import RouterIcon from '@mui/icons-material/Router';
import FilterVintageIcon from '@mui/icons-material/FilterVintage';
import VpnLockIcon from '@mui/icons-material/VpnLock';
import PlayArrowIcon from '@mui/icons-material/PlayArrow';
import LockOpenIcon from '@mui/icons-material/LockOpen';
import VerifiedUserIcon from '@mui/icons-material/VerifiedUser';
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutline';
import ErrorOutlineIcon from '@mui/icons-material/ErrorOutline';
import TravelExploreIcon from '@mui/icons-material/TravelExplore';

// dialog
import Dialog from '@mui/material/Dialog';

import Zoom from '@mui/material/Zoom';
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
  getSpeedDisplay,
  parsePurityDetail,
  SCAMALYTICS_BLACKLIST_KEYS,
  SCAMALYTICS_PROXY_KEYS
} from '../utils';
import { resolveProtocolPresentationFromLink } from 'utils/protocolPresentation';
import { withAlpha } from 'utils/colorUtils';

// components
import PurityTierChip from './PurityTierChip';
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
    return { name: presentation.label, color: presentation.color, icon: <FilterVintageIcon /> };
  }

  if (!presentation.value) {
    return { name: presentation.label, color: presentation.color, icon: <VpnLockIcon /> };
  }

  return {
    name: presentation.label,
    color: presentation.color,
    icon: presentation.icon
  };
};

/**
 * 列表项组件 - 完全自定义布局，避免 MUI ListItemText 的 HTML 嵌套问题
 */
const DetailItem = ({ icon, label, value, isLink, onClick, secondary, noBorder }) => (
  <ListItem
    disablePadding
    sx={{
      py: 1.5,
      borderBottom: noBorder ? 'none' : '1px dashed',
      borderColor: 'divider',
      display: 'block' // 确保根元素不是 flex，以便内部 stack 能够控制
    }}
  >
    <Stack direction="row" alignItems="flex-start" spacing={2} width="100%">
      <Avatar
        sx={{
          width: 36,
          height: 36,
          bgcolor: (theme) => alpha(theme.palette.primary.main, 0.08),
          color: 'primary.main',
          borderRadius: 2,
          mt: 0.5 // 对齐微调
        }}
      >
        {icon}
      </Avatar>
      <Box sx={{ flex: 1, minWidth: 0 }}>
        <Typography variant="caption" color="text.secondary" display="block" mb={0.2}>
          {label}
        </Typography>
        <Box>
          {' '}
          {/* 使用 Box 包裹内容，避免 Typography 嵌套问题 */}
          {value ? (
            <Typography
              variant="body2"
              color={isLink ? 'primary' : 'text.primary'}
              fontWeight={500}
              sx={{
                wordBreak: 'break-all',
                cursor: onClick ? 'pointer' : 'default',
                lineHeight: 1.5,
                '&:hover': onClick ? { textDecoration: 'underline' } : {}
              }}
              onClick={onClick}
              component={isLink ? 'span' : 'p'} // 显式指定 component
            >
              {value}
            </Typography>
          ) : (
            <Typography variant="body2" color="text.disabled">
              -
            </Typography>
          )}
        </Box>
        {secondary && (
          <Box mt={0.5}>
            <Typography variant="caption" color="text.secondary" display="block">
              {secondary}
            </Typography>
          </Box>
        )}
      </Box>
    </Stack>
  </ListItem>
);

/**
 * 节点详情面板组件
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

  const delayStyles = getNodeStatusMetricSx(tokens, delayDisplay.color);
  const speedStyles = getNodeStatusMetricSx(tokens, speedDisplay.color);

  // Common content to be reused in both Dialog and Drawer
  const NodeContent = (
    <>
      {/* 顶部区域 */}
      <Box
        sx={{
          position: 'relative',
          bgcolor: tokens.mutedPanelSurface,
          pb: 3,
          pt: isMobile ? 2 : 3,
          px: 3,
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
        {/* 关闭按钮 (Only needed if not using DialogTitle/Actions standard close in mobile or custom layout) */}
        {!isMobile && (
          <IconButton
            onClick={onClose}
            sx={{ position: 'absolute', right: 16, top: 16, ...getNodeIconButtonSx(theme, tokens, tokens.palette.text.secondary) }}
          >
            <CloseIcon />
          </IconButton>
        )}

        {/* Mobile Swipe Indicator (Optional visual cue) */}
        {isMobile && (
          <Box
            sx={{
              width: 40,
              height: 4,
              bgcolor: 'divider',
              borderRadius: 2,
              mx: 'auto',
              mb: 2,
              opacity: 0.6
            }}
          />
        )}

        {/* 协议与名称核心展示 */}
        <Box sx={{ textAlign: 'center' }}>
          <Box sx={{ position: 'relative', display: 'inline-block', mb: 2 }}>
            <Avatar
              sx={{
                width: 80,
                height: 80,
                bgcolor: protocolInfo.color,
                color: theme.palette.common.white,
                fontSize: 36,
                fontWeight: 'bold',
                boxShadow: `0 8px 24px ${alpha(protocolInfo.color, 0.25)}`,
                border: `4px solid ${tokens.dialogSurface}`
              }}
            >
              {protocolInfo.icon}
            </Avatar>
            <Chip
              icon={<RouterIcon sx={{ fontSize: '12px !important', color: 'inherit !important' }} />}
              label={protocolInfo.name}
              size="small"
              sx={{
                position: 'absolute',
                bottom: -10,
                left: '50%',
                transform: 'translateX(-50%)',
                bgcolor: tokens.elevatedSurface,
                color: protocolInfo.color,
                fontWeight: 700,
                fontSize: 11,
                height: 22,
                boxShadow: theme.shadows[2],
                border: '1px solid',
                borderColor: alpha(protocolInfo.color, 0.2),
                maxWidth: 'none',
                '& .MuiChip-label': {
                  px: 1,
                  display: 'block',
                  whiteSpace: 'nowrap',
                  overflow: 'visible'
                }
              }}
            />
          </Box>

          <Typography variant="h5" fontWeight="800" sx={{ mt: 2, mb: 0.5, lineHeight: 1.3, wordBreak: 'break-word' }}>
            {effectiveName}
          </Typography>

          <Typography variant="caption" sx={{ color: tokens.secondaryText, display: 'block', mb: 0.75 }}>
            {usesRemarkName ? t('nodes.details.currentRemarkName') : t('nodes.details.currentOriginalName')}
            {nameModeHint || remarkHint}
          </Typography>

          {node.Group && (
            <Chip
              label={node.Group}
              size="small"
              variant="outlined"
              sx={{
                color: 'text.secondary',
                borderColor: tokens.softBorder,
                height: 20,
                fontSize: 11,
                fontWeight: 500
              }}
            />
          )}

          {/* 性能指标卡片 */}
          <Stack direction="row" spacing={2} sx={{ mt: 3 }}>
            <Box
              sx={{
                flex: 1,
                p: 1.5,
                borderRadius: 4,
                bgcolor: delayStyles.bg,
                border: '1px solid',
                borderColor: delayStyles.border,
                textAlign: 'center',
                position: 'relative',
                overflow: 'hidden'
              }}
            >
              <Typography variant="caption" fontWeight={600} sx={{ color: delayStyles.color, opacity: 0.9, display: 'block', mb: 0.5 }}>
                {t('nodes.details.metrics.delay')}
              </Typography>
              <Typography variant="h5" fontWeight="800" sx={{ color: delayStyles.color }}>
                {node.DelayTime > 0 ? node.DelayTime : '-'}
                <Typography component="span" variant="caption" sx={{ ml: 0.5, opacity: 0.8 }}>
                  ms
                </Typography>
              </Typography>
              {node.LatencyCheckAt && (
                <Typography variant="caption" sx={{ color: 'text.secondary', opacity: 0.7, display: 'block', mt: 0.5, fontSize: 10 }}>
                  {node.LatencyCheckAt}
                </Typography>
              )}
            </Box>

            <Box
              sx={{
                flex: 1,
                p: 1.5,
                borderRadius: 4,
                bgcolor: speedStyles.bg,
                border: '1px solid',
                borderColor: speedStyles.border,
                textAlign: 'center',
                position: 'relative',
                overflow: 'hidden'
              }}
            >
              <Typography variant="caption" fontWeight={600} sx={{ color: speedStyles.color, opacity: 0.9, display: 'block', mb: 0.5 }}>
                {t('nodes.details.metrics.speed')}
              </Typography>
              <Typography variant="h5" fontWeight="800" sx={{ color: speedStyles.color }}>
                {node.Speed > 0 ? node.Speed.toFixed(1) : '-'}
                <Typography component="span" variant="caption" sx={{ ml: 0.5, opacity: 0.8 }}>
                  MB/s
                </Typography>
              </Typography>
              {node.SpeedCheckAt && (
                <Typography variant="caption" sx={{ color: 'text.secondary', opacity: 0.7, display: 'block', mt: 0.5, fontSize: 10 }}>
                  {node.SpeedCheckAt}
                </Typography>
              )}
            </Box>
          </Stack>
        </Box>
      </Box>

      {/* 滚动详情区域 */}
      <Box sx={{ flex: 1, overflowY: 'auto', px: 3, py: 2, bgcolor: tokens.dialogSurface }}>
        <List disablePadding sx={{ mb: 3 }}>
          <ListItem disablePadding sx={{ py: 1.5, borderBottom: '1px dashed', borderColor: 'divider', display: 'block' }}>
            <Stack direction="row" alignItems="flex-start" spacing={2} width="100%">
              <Box
                sx={{
                  minWidth: 36,
                  height: 36,
                  borderRadius: 12,
                  bgcolor: (theme) => alpha(theme.palette.primary.main, 0.1),
                  color: 'primary.main',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  mt: 0.5
                }}
              >
                <RouterIcon fontSize="small" />
              </Box>
              <Box sx={{ flex: 1 }}>
                <Typography variant="caption" color="text.secondary" display="block" mb={0.5}>
                  {t('nodes.details.nameSettings.title')}
                </Typography>
                <Stack spacing={0.4}>
                  <Typography variant="body2" sx={{ wordBreak: 'break-word', fontWeight: 600 }}>
                    {t('nodes.details.nameSettings.effectiveName', { name: effectiveName || '-' })}
                  </Typography>
                  <Typography variant="caption" color="text.secondary" display="block" sx={{ fontSize: 11, wordBreak: 'break-word' }}>
                    {t('nodes.details.nameSettings.originalName', { name: node.LinkName || '-' })}
                  </Typography>
                  <Typography variant="caption" color="text.secondary" display="block" sx={{ fontSize: 11, wordBreak: 'break-word' }}>
                    {t('nodes.details.nameSettings.remarkName', { name: node.Name || '-' })}
                  </Typography>
                </Stack>
              </Box>
            </Stack>
          </ListItem>

          <DetailItem
            icon={<SourceIcon fontSize="small" />}
            label={t('nodes.details.labels.source')}
            value={node.Source === 'manual' ? t('nodes.details.values.manualAdd') : node.Source}
          />
          {node.DialerProxyName && (
            <DetailItem icon={<LinkIcon fontSize="small" />} label={t('nodes.details.labels.dialerProxy')} value={node.DialerProxyName} />
          )}

          {node.Tags && (
            <ListItem disablePadding sx={{ py: 1.5, borderBottom: '1px dashed', borderColor: 'divider', display: 'block' }}>
              <Stack direction="row" alignItems="flex-start" spacing={2} width="100%">
                <Box
                  sx={{
                    minWidth: 36,
                    height: 36,
                    borderRadius: 12,
                    bgcolor: (theme) => alpha(theme.palette.secondary.main, 0.1),
                    color: 'secondary.main',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    mt: 0.5
                  }}
                >
                  <FolderIcon fontSize="small" />
                </Box>
                <Box sx={{ flex: 1, minWidth: 0 }}>
                  <Typography variant="caption" color="text.secondary" display="block" mb={0.8}>
                    {t('nodes.details.labels.tags')}
                  </Typography>
                  <Stack direction="row" flexWrap="wrap" gap={0.8}>
                    {node.Tags.split(',')
                      .filter((t) => t.trim())
                      .map((tag, idx) => (
                        <Chip
                          key={idx}
                          label={tag.trim()}
                          size="small"
                          sx={{
                            fontSize: 11,
                            height: 24,
                            ...getNodeTagChipSx(theme, tokens, tagColorMap?.[tag.trim()] || theme.palette.primary.main)
                          }}
                        />
                      ))}
                  </Stack>
                </Box>
              </Stack>
            </ListItem>
          )}
        </List>

        <List disablePadding sx={{ mt: 1, mb: 2 }}>
          <DetailItem icon={<PublicIcon fontSize="small" />} label={t('nodes.details.labels.countryRegion')} value={countryDisplay.text} />
          {node.LandingIP && (
            <DetailItem
              icon={<RouterIcon fontSize="small" />}
              label={t('nodes.details.labels.landingIP')}
              value={node.LandingIP}
              isLink
              onClick={() => onIPClick && onIPClick(node.LandingIP)}
              secondary={t('nodes.details.viewIpDetails')}
            />
          )}
          <DetailItem icon={<PublicIcon fontSize="small" />} label={t('nodes.details.labels.ipType')} value={ipTypeDisplay.label} />
          <DetailItem
            icon={<PublicIcon fontSize="small" />}
            label={t('nodes.details.labels.residential')}
            value={residentialDisplay.label}
          />
          <DetailItem
            icon={<PublicIcon fontSize="small" />}
            label={t('nodes.details.labels.qualityStatus')}
            value={qualityStatusDisplay.label}
          />
          <DetailItem
            icon={<PublicIcon fontSize="small" />}
            label={t('nodes.details.labels.fraudScore')}
            value={fraudScoreDisplay.detailLabel || fraudScoreDisplay.label}
          />
        </List>

        {/* 多源 IP 纯净度深度诊断与按需体检卡片 */}
        <Box
          sx={{
            mb: 3,
            p: 2,
            borderRadius: 3,
            bgcolor: tokens.mutedPanelSurface,
            border: '1px solid',
            borderColor: tokens.panelBorder
          }}
        >
          <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
            <Stack direction="row" alignItems="center" spacing={1}>
              <Box
                sx={{
                  width: 32,
                  height: 32,
                  borderRadius: 2,
                  bgcolor: alpha(theme.palette.success.main, isDark ? 0.16 : 0.1),
                  color: 'success.main',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  flexShrink: 0
                }}
              >
                <VerifiedUserIcon fontSize="small" />
              </Box>
              <Box>
                <Typography variant="subtitle2" fontWeight={700} sx={{ lineHeight: 1.2 }}>
                  {t('nodes.purity.panel.title')}
                </Typography>
                <Typography variant="caption" color="text.secondary">
                  {t('nodes.purity.panel.subtitle')}
                </Typography>
              </Box>
            </Stack>

            <Stack direction="row" alignItems="center" spacing={1}>
              <PurityTierChip node={node} size="small" />
              <Button
                size="small"
                variant="contained"
                color="primary"
                disabled={purityChecking}
                onClick={handleDeepPurityCheck}
                startIcon={purityChecking ? <CircularProgress size={14} color="inherit" /> : <TravelExploreIcon fontSize="small" />}
                sx={{
                  borderRadius: 2,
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
            <Stack spacing={1.5} sx={{ mt: 1.75 }}>
              {/* 综合评分、聚合源与缓存状态条 */}
              <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap alignItems="center">
                {typeof purityDetail.score === 'number' && purityDetail.score >= 0 && (
                  <Chip
                    size="small"
                    variant="outlined"
                    label={t('nodes.purity.panel.compositeScore', { score: Math.round(purityDetail.score) })}
                    sx={{ fontWeight: 600, height: 22, fontSize: 11 }}
                  />
                )}
                {typeof purityDetail.rawScore === 'number' &&
                  typeof purityDetail.score === 'number' &&
                  Math.round(purityDetail.rawScore) !== Math.round(purityDetail.score) && (
                    <Chip
                      size="small"
                      variant="outlined"
                      label={t('nodes.purity.panel.rawScore', { score: Math.round(purityDetail.rawScore) })}
                      sx={{ height: 22, fontSize: 11, opacity: 0.85 }}
                    />
                  )}
                {puritySources.map((src) => (
                  <Chip
                    key={`purity-src-${src}`}
                    size="small"
                    label={formatPuritySourceLabel(src)}
                    color="primary"
                    variant="outlined"
                    sx={{ height: 22, fontSize: 11 }}
                  />
                ))}
                {purityDetail.fromCache && (
                  <Chip
                    size="small"
                    label={t('nodes.purity.panel.fromCacheBadge')}
                    color="info"
                    variant="outlined"
                    sx={{ height: 22, fontSize: 11 }}
                  />
                )}
                {purityDetail.checkedAt && (
                  <Typography variant="caption" color="text.secondary" sx={{ ml: 'auto', fontSize: 11 }}>
                    {t('nodes.purity.panel.checkedAt', { time: formatDateTime(purityDetail.checkedAt) })}
                  </Typography>
                )}
              </Stack>

              {purityDetail.scamalyticsSkipped && (
                <Alert severity="info" variant="outlined" sx={{ py: 0.5, borderRadius: 2, '& .MuiAlert-message': { fontSize: 12 } }}>
                  {t('nodes.purity.panel.scamalyticsSkipped')}
                  {purityDetail.scamalyticsReason ? ` (${purityDetail.scamalyticsReason})` : ''}
                </Alert>
              )}

              <Divider sx={{ borderStyle: 'dashed' }} />

              {/* IPPure */}
              {purityDetail.ippure && (
                <Box
                  sx={{
                    p: 1.25,
                    borderRadius: 2,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
                    <Typography variant="caption" fontWeight={700} color="text.primary">
                      IPPure
                    </Typography>
                    <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                      {typeof purityDetail.ippure.fraudScore === 'number' && (
                        <Chip
                          size="small"
                          variant="outlined"
                          label={t('nodes.purity.sources.fraudScore', { score: purityDetail.ippure.fraudScore })}
                          sx={{ height: 22, fontSize: 11 }}
                        />
                      )}
                      <Chip
                        size="small"
                        variant="outlined"
                        color={purityDetail.ippure.isResidential ? 'success' : 'default'}
                        label={
                          purityDetail.ippure.isResidential
                            ? t('nodeConditions.residential.residential')
                            : t('nodeConditions.residential.datacenter')
                        }
                        sx={{ height: 22, fontSize: 11 }}
                      />
                      <Chip
                        size="small"
                        variant="outlined"
                        color={purityDetail.ippure.isBroadcast ? 'warning' : 'success'}
                        label={purityDetail.ippure.isBroadcast ? t('nodeConditions.ipType.broadcast') : t('nodeConditions.ipType.native')}
                        sx={{ height: 22, fontSize: 11 }}
                      />
                    </Stack>
                  </Stack>
                </Box>
              )}

              {/* ipquery.io */}
              {purityDetail.ipquery && (
                <Box
                  sx={{
                    p: 1.25,
                    borderRadius: 2,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack spacing={0.8}>
                    <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
                      <Typography variant="caption" fontWeight={700} color="text.primary">
                        ipquery.io
                      </Typography>
                      <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                        {typeof purityDetail.ipquery.riskScore === 'number' && (
                          <Chip
                            size="small"
                            variant="outlined"
                            label={t('nodes.purity.sources.riskScore', { score: purityDetail.ipquery.riskScore })}
                            sx={{ height: 22, fontSize: 11 }}
                          />
                        )}
                        {ipqueryRiskFlags.length > 0 ? (
                          ipqueryRiskFlags.map((flag) => (
                            <Chip
                              key={`ipq-${flag.key}`}
                              size="small"
                              variant="outlined"
                              color={flag.severity}
                              label={flag.label}
                              sx={{ height: 22, fontSize: 11 }}
                            />
                          ))
                        ) : (
                          <Chip
                            size="small"
                            variant="outlined"
                            color="success"
                            label={t('nodes.purity.sources.noRiskFlags')}
                            sx={{ height: 22, fontSize: 11 }}
                          />
                        )}
                      </Stack>
                    </Stack>
                    {(purityDetail.ipquery.isp || purityDetail.ipquery.org || purityDetail.ipquery.asn) && (
                      <Typography variant="caption" color="text.secondary" sx={{ wordBreak: 'break-word' }}>
                        {[purityDetail.ipquery.isp, purityDetail.ipquery.org, purityDetail.ipquery.asn].filter(Boolean).join(' · ')}
                      </Typography>
                    )}
                  </Stack>
                </Box>
              )}

              {/* ProxyCheck.io */}
              {purityDetail.proxycheck && (
                <Box
                  sx={{
                    p: 1.25,
                    borderRadius: 2,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack spacing={0.6}>
                    <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
                      <Typography variant="caption" fontWeight={700} color="text.primary">
                        ProxyCheck.io
                      </Typography>
                      <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                        {typeof purityDetail.proxycheck.risk === 'number' && (
                          <Chip
                            size="small"
                            variant="outlined"
                            label={t('nodes.purity.sources.riskScore', { score: purityDetail.proxycheck.risk })}
                            sx={{ height: 22, fontSize: 11 }}
                          />
                        )}
                        <Chip
                          size="small"
                          variant="outlined"
                          color={purityDetail.proxycheck.isProxy ? 'error' : 'success'}
                          label={
                            purityDetail.proxycheck.isProxy ? t('nodes.purity.sources.proxyDetected') : t('nodes.purity.sources.proxyClean')
                          }
                          sx={{ height: 22, fontSize: 11 }}
                        />
                        {purityDetail.proxycheck.type && (
                          <Chip size="small" variant="outlined" label={purityDetail.proxycheck.type} sx={{ height: 22, fontSize: 11 }} />
                        )}
                      </Stack>
                    </Stack>
                    {purityDetail.proxycheck.provider && (
                      <Typography variant="caption" color="text.secondary" sx={{ wordBreak: 'break-word' }}>
                        {t('nodes.purity.sources.provider', { provider: purityDetail.proxycheck.provider })}
                      </Typography>
                    )}
                  </Stack>
                </Box>
              )}

              {/* Scamalytics 四源深度报告（含 5 项外部黑名单胶囊与 6 项代理风险标签） */}
              {hasScamalyticsMetrics && (
                <Box
                  sx={{
                    p: 1.25,
                    borderRadius: 2,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack spacing={1}>
                    <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
                      <Typography variant="caption" fontWeight={700} color="text.primary">
                        Scamalytics
                      </Typography>
                      <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                        {typeof scamalyticsData.score === 'number' && (
                          <Chip
                            size="small"
                            variant="outlined"
                            label={t('nodes.purity.sources.fraudScore', { score: scamalyticsData.score })}
                            sx={{ height: 22, fontSize: 11 }}
                          />
                        )}
                        {typeof scamalyticsData.residentialProxyScore === 'number' && scamalyticsData.residentialProxyScore > 0 && (
                          <Chip
                            size="small"
                            variant="outlined"
                            color="warning"
                            label={t('nodes.purity.sources.residentialProxyScore', { score: scamalyticsData.residentialProxyScore })}
                            sx={{ height: 22, fontSize: 11 }}
                          />
                        )}
                        {scamalyticsData.lastProxyProvider && (
                          <Chip
                            size="small"
                            variant="outlined"
                            color="warning"
                            label={t('nodes.purity.sources.lastProxyProvider', { provider: scamalyticsData.lastProxyProvider })}
                            sx={{ height: 22, fontSize: 11 }}
                          />
                        )}
                      </Stack>
                    </Stack>

                    {blacklistEntries.length > 0 && (
                      <Box>
                        <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 0.6, fontWeight: 600 }}>
                          {t('nodes.purity.sources.externalBlacklists')}
                        </Typography>
                        <Stack direction="row" spacing={0.6} flexWrap="wrap" useFlexGap>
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
                                      <ErrorOutlineIcon sx={{ fontSize: '14px !important', color: `${tint} !important` }} />
                                    ) : (
                                      <CheckCircleOutlineIcon sx={{ fontSize: '14px !important', color: `${tint} !important` }} />
                                    )
                                  }
                                  label={item.name}
                                  variant="outlined"
                                  sx={{
                                    height: 22,
                                    fontSize: 11,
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
                      <Box>
                        <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 0.6, fontWeight: 600 }}>
                          {t('nodes.purity.sources.proxyRisks')}
                        </Typography>
                        <Stack direction="row" spacing={0.6} flexWrap="wrap" useFlexGap>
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
                                      <ErrorOutlineIcon sx={{ fontSize: '14px !important', color: `${tint} !important` }} />
                                    ) : (
                                      <CheckCircleOutlineIcon sx={{ fontSize: '14px !important', color: `${tint} !important` }} />
                                    )
                                  }
                                  label={item.name}
                                  variant="outlined"
                                  sx={{
                                    height: 22,
                                    fontSize: 11,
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
                  </Stack>
                </Box>
              )}
            </Stack>
          ) : (
            <Typography variant="caption" color="text.secondary" display="block" sx={{ mt: 1.25, lineHeight: 1.6 }}>
              {t('nodes.purity.panel.emptyHint')}
            </Typography>
          )}
        </Box>

        <List disablePadding sx={{ mt: 0, mb: 3 }}>
          {unlockDisplay && (
            <ListItem disablePadding sx={{ py: 1.5, borderBottom: '1px dashed', borderColor: 'divider', display: 'block' }}>
              <Stack direction="row" alignItems="flex-start" spacing={2} width="100%">
                <Box
                  sx={{
                    minWidth: 36,
                    height: 36,
                    borderRadius: 12,
                    bgcolor: (theme) => alpha(theme.palette.info.main, 0.1),
                    color: 'info.main',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    mt: 0.5
                  }}
                >
                  <LockOpenIcon fontSize="small" />
                </Box>
                <Box sx={{ flex: 1, minWidth: 0 }}>
                  <Typography variant="caption" color="text.secondary" display="block" mb={0.8}>
                    {t('nodes.details.unlockCheck')}
                  </Typography>
                  {unlockDisplay.items.length > 0 ? (
                    <Stack spacing={1}>
                      <Stack direction="row" flexWrap="wrap" gap={0.8} useFlexGap>
                        {unlockDisplay.items.map((item) => (
                          <Chip
                            key={`unlock-detail-${item.provider}`}
                            label={`${item.providerLabel} · ${item.statusLabel}${item.region ? ` · ${item.region}` : ''}`}
                            size="small"
                            color={item.color}
                            variant={item.variant}
                            sx={{ fontSize: 11, height: 24, borderRadius: 1.5 }}
                          />
                        ))}
                      </Stack>
                      <Stack spacing={0.8}>
                        {unlockDisplay.items
                          .filter((item) => item.reason || item.detail)
                          .map((item) => (
                            <Typography
                              key={`unlock-reason-${item.provider}`}
                              variant="caption"
                              color="text.secondary"
                              display="block"
                              sx={{
                                lineHeight: 1.7,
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
                      <Typography variant="caption" color="text.secondary">
                        {t('nodes.details.recentCheck', { time: formatDateTime(unlockDisplay.checkedAt) })}
                      </Typography>
                    </Stack>
                  ) : (
                    <Typography variant="body2" color="text.disabled">
                      {t('nodes.details.noUnlockResults')}
                    </Typography>
                  )}
                </Box>
              </Stack>
            </ListItem>
          )}
          <DetailItem
            icon={<AccessTimeIcon fontSize="small" />}
            label={t('nodes.details.labels.updatedAt')}
            value={formatDateTime(node.UpdatedAt)}
            noBorder
          />
        </List>
      </Box>
    </>
  );

  // Common Action Bar
  const ActionBar = (
    <Box
      sx={{
        p: 2,
        pb: isMobile ? 3 : 2, // Extra padding for bottom safe area on mobile
        bgcolor: tokens.mutedPanelSurface,
        borderTop: '1px solid',
        borderColor: tokens.panelBorder,
        display: 'flex',
        alignItems: 'center',
        gap: 1.5,
        zIndex: 10
      }}
    >
      <Button
        variant="contained"
        color="primary"
        startIcon={<PlayArrowIcon />}
        onClick={() => {
          onSpeedTest(node);
          onClose();
        }}
        fullWidth
        sx={{
          ...getNodeActionButtonSx(theme, tokens, tokens.palette.primary.main, { variant: 'solid' }),
          borderRadius: 3,
          height: 48,
          fontWeight: 700,
          fontSize: 15,
          textTransform: 'none'
        }}
      >
        {t('nodes.details.actions.runNow')}
      </Button>

      <Stack direction="row" spacing={1}>
        <Tooltip title={t('nodes.details.actions.copyLink')}>
          <IconButton
            onClick={() => onCopy(node.Link)}
            color="primary"
            sx={{
              borderRadius: 3,
              width: 48,
              height: 48,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.primary.main)
            }}
          >
            <ContentCopyIcon fontSize="small" />
          </IconButton>
        </Tooltip>

        <Tooltip title={t('nodes.details.actions.editProtocol')}>
          <IconButton
            onClick={() => {
              onOpenRawProtocol?.(node);
            }}
            color="warning"
            sx={{
              borderRadius: 3,
              width: 48,
              height: 48,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.warning.main)
            }}
          >
            <TuneIcon fontSize="small" />
          </IconButton>
        </Tooltip>

        <Tooltip title={t('nodes.details.actions.edit')}>
          <IconButton
            onClick={() => {
              onEdit(node);
              onClose();
            }}
            color="info"
            sx={{
              borderRadius: 3,
              width: 48,
              height: 48,
              ...getNodeIconButtonSx(theme, tokens, tokens.palette.info.main)
            }}
          >
            <EditIcon fontSize="small" />
          </IconButton>
        </Tooltip>

        <Tooltip title={t('nodes.details.actions.delete')}>
          <IconButton
            onClick={() => {
              onDelete(node);
              onClose();
            }}
            color="error"
            sx={{
              borderRadius: 3,
              width: 48,
              height: 48,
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
              borderTopLeftRadius: 24,
              borderTopRightRadius: 24,
              maxHeight: '85vh',
              overflow: 'hidden', // Let children scroll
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
          maxWidth="sm"
          fullWidth
          TransitionComponent={Zoom}
          PaperProps={{
            sx: {
              ...getNodeDialogPaperSx(theme, tokens, protocolInfo.color || tokens.palette.primary.main),
              borderRadius: 4,
              display: 'flex',
              flexDirection: 'column',
              maxHeight: 'calc(100% - 64px)'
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
