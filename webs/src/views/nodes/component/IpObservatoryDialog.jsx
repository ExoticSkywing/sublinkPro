import PropTypes from 'prop-types';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';

// material-ui
import { useTheme, alpha } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Dialog from '@mui/material/Dialog';
import IconButton from '@mui/material/IconButton';
import InputAdornment from '@mui/material/InputAdornment';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import Zoom from '@mui/material/Zoom';

// icons
import ClearIcon from '@mui/icons-material/Clear';
import CloseIcon from '@mui/icons-material/Close';
import HistoryIcon from '@mui/icons-material/History';
import HubIcon from '@mui/icons-material/Hub';
import RefreshIcon from '@mui/icons-material/Refresh';
import SecurityIcon from '@mui/icons-material/Security';
import SyncAltIcon from '@mui/icons-material/SyncAlt';
import TravelExploreIcon from '@mui/icons-material/TravelExplore';
import TuneIcon from '@mui/icons-material/Tune';

import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { inspectTargetIpPurity } from 'api/nodes';
import { withAlpha } from 'utils/colorUtils';
import { getNodeActionButtonSx, getNodeDialogPaperSx, getNodeFieldControlSx, getNodeIconButtonSx, getNodeThemeTokens } from '../nodeTheme';
import PurityReportCard from './PurityReportCard';

const RECENT_STORAGE_KEY = 'paraspace_ip_observatory_recent';
const MAX_RECENT_IPS = 5;

const loadRecentIps = () => {
  try {
    const raw = localStorage.getItem(RECENT_STORAGE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter((item) => typeof item === 'string' && item.trim())
      .map((item) => item.trim())
      .slice(0, MAX_RECENT_IPS);
  } catch {
    return [];
  }
};

const persistRecentIps = (list) => {
  try {
    localStorage.setItem(RECENT_STORAGE_KEY, JSON.stringify(list.slice(0, MAX_RECENT_IPS)));
  } catch {
    // 忽略隐私模式或存储受限错误
  }
};

const isBasicIpFormat = (value) => {
  if (!value) return false;
  // IPv4 或 IPv6 基础格式快速校验，严格合法性由后端 net.ParseIP 最终兜底
  const ipv4Pattern = /^(?:\d{1,3}\.){3}\d{1,3}$/;
  const ipv6Pattern = /^[0-9a-fA-F:]+$/;
  return ipv4Pattern.test(value) || (value.includes(':') && ipv6Pattern.test(value));
};

/**
 * 独立「IP 纯净度观测台」弹窗
 * 支持对任意公网 IPv4 / IPv6 发起深度多源体检，并自动联动同步同落地 IP 节点的纯净度评级
 */
export default function IpObservatoryDialog({
  open,
  initialIp = '',
  onClose,
  onOpenSettings = null,
  onNodesUpdated = null,
  onCopy = null,
  showMessage = null
}) {
  const theme = useTheme();
  const { t } = useTranslation();
  const isMobile = useMediaQuery(theme.breakpoints.down('sm'));
  const { isDark } = useResolvedColorScheme();
  const tokens = useMemo(() => getNodeThemeTokens(theme, isDark), [theme, isDark]);

  const [ipInput, setIpInput] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [result, setResult] = useState(null);
  const [recentIps, setRecentIps] = useState(() => loadRecentIps());

  const requestSeqRef = useRef(0);

  const recordRecentIp = useCallback((targetIp) => {
    const clean = String(targetIp || '').trim();
    if (!clean) return;
    setRecentIps((prev) => {
      const next = [clean, ...prev.filter((item) => item !== clean)].slice(0, MAX_RECENT_IPS);
      persistRecentIps(next);
      return next;
    });
  }, []);

  const handleInspect = useCallback(
    async (rawTarget, force = false) => {
      const targetIp = String(rawTarget !== undefined ? rawTarget : ipInput).trim();
      if (!targetIp) {
        setError(t('nodes.observatory.errors.emptyIp'));
        return;
      }
      if (!isBasicIpFormat(targetIp)) {
        setError(t('nodes.observatory.errors.invalidIp'));
        return;
      }

      const seq = requestSeqRef.current + 1;
      requestSeqRef.current = seq;

      setIpInput(targetIp);
      setError('');
      setLoading(true);

      try {
        const res = await inspectTargetIpPurity({ ip: targetIp, deep: true, force });
        if (requestSeqRef.current !== seq) return;

        if (res?.code !== 200 || !res?.data?.report) {
          setError(res?.msg || t('nodes.observatory.errors.inspectFailed'));
          return;
        }

        const payload = res.data;
        const resolvedIp = payload.ip || targetIp;
        const matchedNodeCount = Number(payload.matchedNodeCount || 0);

        setResult({
          ip: resolvedIp,
          report: payload.report,
          matchedNodeCount
        });
        recordRecentIp(resolvedIp);

        if (matchedNodeCount > 0) {
          onNodesUpdated?.();
          showMessage?.(t('nodes.observatory.matchedNodesSyncedToast', { count: matchedNodeCount }), 'success');
        }
      } catch (err) {
        if (requestSeqRef.current !== seq) return;
        setError(err?.response?.data?.msg || err?.message || t('nodes.observatory.errors.inspectFailed'));
      } finally {
        if (requestSeqRef.current === seq) {
          setLoading(false);
        }
      }
    },
    [ipInput, onNodesUpdated, recordRecentIp, showMessage, t]
  );

  useEffect(() => {
    if (!open) return;
    const trimmed = String(initialIp || '').trim();
    if (trimmed) {
      setIpInput(trimmed);
      handleInspect(trimmed, false);
    }
    // 仅在弹窗打开或 initialIp 变化时自动触发
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, initialIp]);

  const handleClearRecent = () => {
    setRecentIps([]);
    persistRecentIps([]);
  };

  const handleFormSubmit = (event) => {
    event.preventDefault();
    if (!loading) {
      handleInspect(ipInput, false);
    }
  };

  const highlights = [
    {
      key: 'freeSources',
      icon: <HubIcon sx={{ fontSize: 16 }} />,
      title: t('nodes.observatory.highlights.freeSourcesTitle'),
      desc: t('nodes.observatory.highlights.freeSourcesDesc')
    },
    {
      key: 'radarDnsbl',
      icon: <SecurityIcon sx={{ fontSize: 16 }} />,
      title: t('nodes.observatory.highlights.radarDnsblTitle'),
      desc: t('nodes.observatory.highlights.radarDnsblDesc')
    },
    {
      key: 'nodeSync',
      icon: <SyncAltIcon sx={{ fontSize: 16 }} />,
      title: t('nodes.observatory.highlights.nodeSyncTitle'),
      desc: t('nodes.observatory.highlights.nodeSyncDesc')
    }
  ];

  return (
    <Dialog
      open={open}
      onClose={onClose}
      fullWidth
      maxWidth="md"
      fullScreen={isMobile}
      TransitionComponent={Zoom}
      PaperProps={{
        sx: {
          ...getNodeDialogPaperSx(theme, tokens, theme.palette.primary.main),
          borderRadius: isMobile ? 0 : 3,
          maxWidth: isMobile ? '100%' : 820,
          maxHeight: isMobile ? '100vh' : '90vh',
          display: 'flex',
          flexDirection: 'column'
        }
      }}
    >
      {/* 顶栏 */}
      <Box
        sx={{
          px: isMobile ? 2 : 2.5,
          py: 1.65,
          borderBottom: '1px solid',
          borderColor: tokens.softBorder,
          bgcolor: tokens.headerSurface
        }}
      >
        <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1}>
          <Stack direction="row" alignItems="center" spacing={1.15} sx={{ minWidth: 0 }}>
            <Box
              sx={{
                width: 34,
                height: 34,
                borderRadius: 2,
                bgcolor: alpha(theme.palette.primary.main, isDark ? 0.18 : 0.1),
                color: 'primary.main',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                flexShrink: 0
              }}
            >
              <TravelExploreIcon sx={{ fontSize: 20 }} />
            </Box>
            <Box sx={{ minWidth: 0 }}>
              <Typography variant="subtitle1" fontWeight={700} noWrap sx={{ fontSize: 15.5, lineHeight: 1.25 }}>
                {t('nodes.observatory.title')}
              </Typography>
              <Typography variant="caption" color="text.secondary" noWrap sx={{ display: 'block', fontSize: 11.5 }}>
                {t('nodes.observatory.subtitle')}
              </Typography>
            </Box>
          </Stack>

          <Stack direction="row" alignItems="center" spacing={0.75} flexShrink={0}>
            {onOpenSettings && (
              <Button
                size="small"
                variant="outlined"
                startIcon={<TuneIcon sx={{ fontSize: 15 }} />}
                onClick={onOpenSettings}
                sx={{
                  ...getNodeActionButtonSx(theme, tokens, theme.palette.primary.main, { variant: 'soft' }),
                  minHeight: 32,
                  px: 1.15,
                  fontSize: 12
                }}
              >
                {isMobile ? t('nodes.observatory.settingsShort') : t('nodes.observatory.settingsButton')}
              </Button>
            )}
            <IconButton size="small" onClick={onClose} sx={{ ...getNodeIconButtonSx(theme, tokens), width: 32, height: 32 }}>
              <CloseIcon sx={{ fontSize: 17 }} />
            </IconButton>
          </Stack>
        </Stack>
      </Box>

      {/* 内容主体 */}
      <Box sx={{ flex: 1, overflowY: 'auto', px: isMobile ? 2 : 2.5, py: 2, bgcolor: tokens.dialogSurface }}>
        <Stack spacing={1.75}>
          {/* 搜索栏与历史记录 */}
          <Box
            component="form"
            onSubmit={handleFormSubmit}
            sx={{
              p: 1.5,
              borderRadius: 2.25,
              bgcolor: tokens.mutedPanelSurface,
              border: '1px solid',
              borderColor: tokens.panelBorder
            }}
          >
            <Stack spacing={1.1}>
              <Stack direction={{ xs: 'column', sm: 'row' }} spacing={1} alignItems={{ xs: 'stretch', sm: 'center' }}>
                <TextField
                  fullWidth
                  size="small"
                  value={ipInput}
                  onChange={(e) => {
                    setIpInput(e.target.value);
                    if (error) setError('');
                  }}
                  placeholder={t('nodes.observatory.ipPlaceholder')}
                  disabled={loading}
                  InputProps={{
                    sx: { fontFamily: 'monospace', fontSize: 13.5 },
                    endAdornment: ipInput ? (
                      <InputAdornment position="end">
                        <IconButton
                          size="small"
                          onClick={() => {
                            setIpInput('');
                            setError('');
                          }}
                          disabled={loading}
                        >
                          <ClearIcon sx={{ fontSize: 16 }} />
                        </IconButton>
                      </InputAdornment>
                    ) : null
                  }}
                  sx={getNodeFieldControlSx(tokens)}
                />

                <Stack direction="row" spacing={0.85} flexShrink={0}>
                  <Button
                    type="submit"
                    variant="contained"
                    color="primary"
                    disabled={loading}
                    startIcon={loading ? <CircularProgress size={14} color="inherit" /> : <TravelExploreIcon sx={{ fontSize: 17 }} />}
                    sx={{
                      flex: { xs: 1, sm: 'none' },
                      minHeight: 38,
                      px: 2,
                      borderRadius: 2,
                      textTransform: 'none',
                      fontWeight: 600,
                      whiteSpace: 'nowrap'
                    }}
                  >
                    {loading ? t('nodes.observatory.inspecting') : t('nodes.observatory.inspectButton')}
                  </Button>

                  <Tooltip title={t('nodes.observatory.forceRefreshTooltip')} arrow>
                    <span>
                      <IconButton
                        disabled={loading || !ipInput.trim()}
                        onClick={() => handleInspect(ipInput, true)}
                        sx={{
                          ...getNodeIconButtonSx(theme, tokens, theme.palette.primary.main),
                          width: 38,
                          height: 38,
                          borderRadius: 2
                        }}
                      >
                        <RefreshIcon sx={{ fontSize: 18 }} />
                      </IconButton>
                    </span>
                  </Tooltip>
                </Stack>
              </Stack>

              {recentIps.length > 0 && (
                <Stack direction="row" alignItems="center" spacing={0.6} flexWrap="wrap" useFlexGap>
                  <Stack direction="row" alignItems="center" spacing={0.35} sx={{ color: 'text.secondary' }}>
                    <HistoryIcon sx={{ fontSize: 13.5 }} />
                    <Typography variant="caption" sx={{ fontSize: 11, fontWeight: 600 }}>
                      {t('nodes.observatory.recentLabel')}
                    </Typography>
                  </Stack>

                  {recentIps.map((recentIp) => {
                    const isActive = result?.ip === recentIp;
                    return (
                      <Chip
                        key={`recent-${recentIp}`}
                        size="small"
                        label={recentIp}
                        clickable
                        disabled={loading}
                        onClick={() => handleInspect(recentIp, false)}
                        variant={isActive ? 'filled' : 'outlined'}
                        color={isActive ? 'primary' : 'default'}
                        sx={{
                          height: 22,
                          fontSize: 11,
                          fontFamily: 'monospace',
                          fontWeight: isActive ? 700 : 500,
                          borderColor: isActive ? undefined : tokens.softBorder
                        }}
                      />
                    );
                  })}

                  <Button
                    size="small"
                    variant="text"
                    color="inherit"
                    onClick={handleClearRecent}
                    disabled={loading}
                    sx={{
                      minWidth: 0,
                      px: 0.65,
                      py: 0.1,
                      fontSize: 11,
                      color: 'text.secondary',
                      textTransform: 'none',
                      '&:hover': { color: 'text.primary' }
                    }}
                  >
                    {t('nodes.observatory.clearRecent')}
                  </Button>
                </Stack>
              )}
            </Stack>
          </Box>

          {/* 错误提示 */}
          {error && (
            <Alert severity="error" variant="outlined" sx={{ borderRadius: 2 }}>
              {error}
            </Alert>
          )}

          {/* 查询进行中进度条 */}
          {loading && (
            <Box
              sx={{
                p: 1.5,
                borderRadius: 2,
                bgcolor: withAlpha(theme.palette.primary.main, isDark ? 0.1 : 0.05),
                border: '1px solid',
                borderColor: withAlpha(theme.palette.primary.main, isDark ? 0.3 : 0.2)
              }}
            >
              <Stack spacing={0.85}>
                <Stack direction="row" alignItems="center" spacing={1}>
                  <CircularProgress size={15} />
                  <Typography variant="caption" fontWeight={600} color="primary.main" sx={{ fontSize: 12 }}>
                    {t('nodes.observatory.loadingMessage', { ip: ipInput.trim() })}
                  </Typography>
                </Stack>
                <LinearProgress sx={{ borderRadius: 99, height: 4 }} />
              </Stack>
            </Box>
          )}

          {/* 观测结果区 */}
          {result?.report ? (
            <Stack spacing={1.25}>
              {result.matchedNodeCount > 0 && (
                <Alert severity="success" variant="outlined" sx={{ py: 0.35, borderRadius: 2, '& .MuiAlert-message': { fontSize: 12 } }}>
                  {t('nodes.observatory.matchedNodesBanner', { count: result.matchedNodeCount, ip: result.ip })}
                </Alert>
              )}

              <PurityReportCard report={result.report} ip={result.ip} defaultExpanded onOpenSettings={onOpenSettings} onCopy={onCopy} />
            </Stack>
          ) : (
            !loading && (
              <Box
                sx={{
                  p: 2,
                  borderRadius: 2.25,
                  bgcolor: tokens.mutedPanelSurface,
                  border: '1px dashed',
                  borderColor: tokens.softBorder
                }}
              >
                <Stack spacing={1.5}>
                  <Typography variant="body2" fontWeight={600} color="text.primary" sx={{ fontSize: 13 }}>
                    {t('nodes.observatory.emptyTitle')}
                  </Typography>
                  <Box
                    sx={{
                      display: 'grid',
                      gridTemplateColumns: { xs: '1fr', sm: 'repeat(3, minmax(0, 1fr))' },
                      gap: 1.1
                    }}
                  >
                    {highlights.map((item) => (
                      <Box
                        key={item.key}
                        sx={{
                          p: 1.25,
                          borderRadius: 1.75,
                          bgcolor: tokens.nestedPanelSurface,
                          border: '1px solid',
                          borderColor: tokens.softBorder
                        }}
                      >
                        <Stack spacing={0.55}>
                          <Stack direction="row" alignItems="center" spacing={0.65} sx={{ color: 'primary.main' }}>
                            {item.icon}
                            <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 12 }}>
                              {item.title}
                            </Typography>
                          </Stack>
                          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, lineHeight: 1.45 }}>
                            {item.desc}
                          </Typography>
                        </Stack>
                      </Box>
                    ))}
                  </Box>
                </Stack>
              </Box>
            )
          )}
        </Stack>
      </Box>
    </Dialog>
  );
}

IpObservatoryDialog.propTypes = {
  open: PropTypes.bool.isRequired,
  initialIp: PropTypes.string,
  onClose: PropTypes.func.isRequired,
  onOpenSettings: PropTypes.func,
  onNodesUpdated: PropTypes.func,
  onCopy: PropTypes.func,
  showMessage: PropTypes.func
};
