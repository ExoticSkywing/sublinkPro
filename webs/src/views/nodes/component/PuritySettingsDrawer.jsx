import PropTypes from 'prop-types';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';

// material-ui
import { useTheme, alpha } from '@mui/material/styles';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Drawer from '@mui/material/Drawer';
import IconButton from '@mui/material/IconButton';
import InputAdornment from '@mui/material/InputAdornment';
import Link from '@mui/material/Link';
import Skeleton from '@mui/material/Skeleton';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

// icons
import CheckCircleOutlineIcon from '@mui/icons-material/CheckCircleOutline';
import CloseIcon from '@mui/icons-material/Close';
import DeleteOutlineIcon from '@mui/icons-material/DeleteOutline';
import ErrorOutlineIcon from '@mui/icons-material/ErrorOutline';
import HubIcon from '@mui/icons-material/Hub';
import KeyIcon from '@mui/icons-material/Key';
import OpenInNewIcon from '@mui/icons-material/OpenInNew';
import PlayArrowIcon from '@mui/icons-material/PlayArrow';
import RadarIcon from '@mui/icons-material/TrackChanges';
import RestoreIcon from '@mui/icons-material/Restore';
import SaveIcon from '@mui/icons-material/Save';
import SyncIcon from '@mui/icons-material/Sync';
import TuneIcon from '@mui/icons-material/Tune';
import VisibilityIcon from '@mui/icons-material/Visibility';
import VisibilityOffIcon from '@mui/icons-material/VisibilityOff';

import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { getPurityEngineSettings, refreshPurityCidrRadar, savePurityEngineSettings, testPurityProviderKey } from 'api/nodes';
import { withAlpha } from 'utils/colorUtils';
import { formatDateTime } from '../utils';
import { getNodeActionButtonSx, getNodeFieldControlSx, getNodeIconButtonSx, getNodeThemeTokens } from '../nodeTheme';

const KEEP_SENTINEL = '__KEEP__';

const buildInitialDrafts = (providers) => {
  const drafts = {};
  (Array.isArray(providers) ? providers : []).forEach((item) => {
    if (!item?.id) return;
    drafts[item.id] = {
      mode: item.configured ? 'keep' : 'edit',
      value: ''
    };
  });
  return drafts;
};

/**
 * 即插即用「IP 纯净度引擎 & API Key 设置」侧边抽屉
 * - 展示默认内置免费源数、本地 CIDR 威胁/机房雷达状态与一键同步
 * - 管理 6 个可选扩展 API Key 槽位（留空自动跳过，支持单槽位实时连通测试与热更新保存）
 */
export default function PuritySettingsDrawer({ open, onClose, showMessage = null }) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const tokens = useMemo(() => getNodeThemeTokens(theme, isDark), [theme, isDark]);

  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState('');
  const [settings, setSettings] = useState(null);
  const [keyDrafts, setKeyDrafts] = useState({});
  const [visibleMap, setVisibleMap] = useState({});
  const [testingMap, setTestingMap] = useState({});
  const [testResultMap, setTestResultMap] = useState({});
  const [refreshingRadar, setRefreshingRadar] = useState(false);
  const [saving, setSaving] = useState(false);

  const successTint = isDark ? '#4ade80' : '#15803d';
  const dangerTint = isDark ? '#f87171' : '#dc2626';
  const warningTint = isDark ? '#fbbf24' : '#d97706';
  const infoTint = isDark ? '#60a5fa' : '#2563eb';

  const applySettingsPayload = useCallback((payload) => {
    if (!payload || typeof payload !== 'object') return;
    setSettings(payload);
    setKeyDrafts(buildInitialDrafts(payload.providers));
  }, []);

  const fetchSettings = useCallback(async () => {
    setLoading(true);
    setLoadError('');
    try {
      const res = await getPurityEngineSettings();
      if (res?.code !== 200 || !res?.data) {
        setLoadError(res?.msg || t('nodes.puritySettings.errors.loadFailed'));
        return;
      }
      applySettingsPayload(res.data);
    } catch (err) {
      setLoadError(err?.response?.data?.msg || err?.message || t('nodes.puritySettings.errors.loadFailed'));
    } finally {
      setLoading(false);
    }
  }, [applySettingsPayload, t]);

  useEffect(() => {
    if (!open) return;
    setVisibleMap({});
    setTestResultMap({});
    setTestingMap({});
    fetchSettings();
  }, [open, fetchSettings]);

  const providers = useMemo(() => (Array.isArray(settings?.providers) ? settings.providers : []), [settings?.providers]);

  const dirtyCount = useMemo(() => {
    return providers.reduce((count, provider) => {
      const draft = keyDrafts[provider.id];
      if (!draft) return count;
      if (draft.mode === 'clear' && provider.configured) return count + 1;
      if (draft.mode === 'edit' && draft.value.trim() !== '') return count + 1;
      return count;
    }, 0);
  }, [keyDrafts, providers]);

  const handleKeyInputChange = (providerId, nextValue) => {
    setKeyDrafts((prev) => ({
      ...prev,
      [providerId]: {
        mode: 'edit',
        value: nextValue
      }
    }));
    setTestResultMap((prev) => {
      if (!prev[providerId]) return prev;
      const next = { ...prev };
      delete next[providerId];
      return next;
    });
  };

  const handleClearProvider = (provider) => {
    setKeyDrafts((prev) => ({
      ...prev,
      [provider.id]: provider.configured ? { mode: 'clear', value: '' } : { mode: 'edit', value: '' }
    }));
    setTestResultMap((prev) => {
      if (!prev[provider.id]) return prev;
      const next = { ...prev };
      delete next[provider.id];
      return next;
    });
  };

  const handleRestoreProvider = (provider) => {
    setKeyDrafts((prev) => ({
      ...prev,
      [provider.id]: { mode: 'keep', value: '' }
    }));
    setTestResultMap((prev) => {
      if (!prev[provider.id]) return prev;
      const next = { ...prev };
      delete next[provider.id];
      return next;
    });
  };

  const handleToggleVisible = (providerId) => {
    setVisibleMap((prev) => ({ ...prev, [providerId]: !prev[providerId] }));
  };

  const handleTestKey = async (provider) => {
    const draft = keyDrafts[provider.id] || { mode: provider.configured ? 'keep' : 'edit', value: '' };
    let apiKeyPayload = '';
    if (draft.mode === 'edit' && draft.value.trim()) {
      apiKeyPayload = draft.value.trim();
    } else if (draft.mode === 'keep' && provider.configured) {
      apiKeyPayload = KEEP_SENTINEL;
    } else {
      return;
    }

    setTestingMap((prev) => ({ ...prev, [provider.id]: true }));
    try {
      const res = await testPurityProviderKey({
        provider: provider.id,
        apiKey: apiKeyPayload
      });
      if (res?.code !== 200 || !res?.data) {
        setTestResultMap((prev) => ({
          ...prev,
          [provider.id]: {
            valid: false,
            latencyMs: 0,
            summary: res?.msg || t('nodes.puritySettings.testFailedGeneric')
          }
        }));
        return;
      }
      setTestResultMap((prev) => ({
        ...prev,
        [provider.id]: {
          valid: Boolean(res.data.valid),
          latencyMs: Number(res.data.latencyMs || 0),
          summary: res.data.summary || ''
        }
      }));
    } catch (err) {
      setTestResultMap((prev) => ({
        ...prev,
        [provider.id]: {
          valid: false,
          latencyMs: 0,
          summary: err?.response?.data?.msg || err?.message || t('nodes.puritySettings.testFailedGeneric')
        }
      }));
    } finally {
      setTestingMap((prev) => ({ ...prev, [provider.id]: false }));
    }
  };

  const handleRefreshRadar = async () => {
    setRefreshingRadar(true);
    try {
      const res = await refreshPurityCidrRadar();
      if (res?.code !== 200) {
        showMessage?.(res?.msg || t('nodes.puritySettings.errors.radarRefreshFailed'), 'error');
        return;
      }
      const radarPayload = res?.data?.cidrRadar || (res?.data && typeof res.data === 'object' ? res.data : null);
      if (radarPayload && typeof radarPayload === 'object') {
        setSettings((prev) => (prev ? { ...prev, cidrRadar: { ...prev.cidrRadar, ...radarPayload } } : prev));
      } else {
        await fetchSettings();
      }
      showMessage?.(t('nodes.puritySettings.radarRefreshedToast'), 'success');
    } catch (err) {
      showMessage?.(err?.response?.data?.msg || err?.message || t('nodes.puritySettings.errors.radarRefreshFailed'), 'error');
    } finally {
      setRefreshingRadar(false);
    }
  };

  const handleSave = async () => {
    const keysPayload = {};
    providers.forEach((provider) => {
      const draft = keyDrafts[provider.id];
      if (!draft) {
        keysPayload[provider.id] = provider.configured ? KEEP_SENTINEL : '';
        return;
      }
      if (draft.mode === 'clear') {
        keysPayload[provider.id] = '';
      } else if (draft.mode === 'keep' && provider.configured) {
        keysPayload[provider.id] = KEEP_SENTINEL;
      } else {
        const trimmed = draft.value.trim();
        keysPayload[provider.id] = trimmed || (provider.configured ? KEEP_SENTINEL : '');
      }
    });

    setSaving(true);
    try {
      const res = await savePurityEngineSettings({ keys: keysPayload });
      if (res?.code !== 200) {
        showMessage?.(res?.msg || t('nodes.puritySettings.errors.saveFailed'), 'error');
        return;
      }
      if (res?.data && Array.isArray(res.data.providers)) {
        applySettingsPayload(res.data);
      } else {
        await fetchSettings();
      }
      setTestResultMap({});
      showMessage?.(t('nodes.puritySettings.savedToast'), 'success');
    } catch (err) {
      showMessage?.(err?.response?.data?.msg || err?.message || t('nodes.puritySettings.errors.saveFailed'), 'error');
    } finally {
      setSaving(false);
    }
  };

  const cidrRadar = settings?.cidrRadar || null;
  const radarReady = Boolean(cidrRadar?.ready);
  const freeSourceCount = Number(settings?.freeSourceCount || 25);
  const activeKeyCount = Number(settings?.activeKeyCount || 0);

  return (
    <Drawer
      anchor="right"
      open={open}
      onClose={onClose}
      PaperProps={{
        sx: {
          width: { xs: '100%', sm: 520 },
          maxWidth: '100vw',
          display: 'flex',
          flexDirection: 'column',
          bgcolor: tokens.dialogSurface,
          backgroundImage: tokens.dialogSurfaceGradient,
          borderLeft: '1px solid',
          borderColor: tokens.panelBorder
        }
      }}
    >
      {/* 顶栏 */}
      <Box
        sx={{
          px: 2.25,
          py: 1.75,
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
              <TuneIcon sx={{ fontSize: 19 }} />
            </Box>
            <Box sx={{ minWidth: 0 }}>
              <Stack direction="row" alignItems="center" spacing={0.75}>
                <Typography variant="subtitle1" fontWeight={700} noWrap sx={{ fontSize: 15, lineHeight: 1.25 }}>
                  {t('nodes.puritySettings.title')}
                </Typography>
                {settings?.engineVersion && (
                  <Chip
                    size="small"
                    label={typeof settings.engineVersion === 'number' ? `v${settings.engineVersion}` : settings.engineVersion}
                    color="primary"
                    variant="outlined"
                    sx={{ height: 19, fontSize: 10, fontWeight: 700 }}
                  />
                )}
              </Stack>
              <Typography variant="caption" color="text.secondary" noWrap sx={{ display: 'block', fontSize: 11.5 }}>
                {t('nodes.puritySettings.subtitle')}
              </Typography>
            </Box>
          </Stack>

          <IconButton size="small" onClick={onClose} sx={{ ...getNodeIconButtonSx(theme, tokens), width: 32, height: 32 }}>
            <CloseIcon sx={{ fontSize: 17 }} />
          </IconButton>
        </Stack>
      </Box>

      {/* 可滚动内容区 */}
      <Box sx={{ flex: 1, overflowY: 'auto', px: 2.25, py: 2 }}>
        {loading && !settings ? (
          <Stack spacing={1.5}>
            <Skeleton variant="rounded" height={110} sx={{ borderRadius: 2 }} />
            <Skeleton variant="rounded" height={60} sx={{ borderRadius: 2 }} />
            <Skeleton variant="rounded" height={105} sx={{ borderRadius: 2 }} />
            <Skeleton variant="rounded" height={105} sx={{ borderRadius: 2 }} />
          </Stack>
        ) : (
          <Stack spacing={1.75}>
            {loadError && (
              <Alert
                severity="error"
                variant="outlined"
                action={
                  <Button size="small" color="inherit" onClick={fetchSettings}>
                    {t('common.refresh')}
                  </Button>
                }
                sx={{ borderRadius: 2 }}
              >
                {loadError}
              </Alert>
            )}

            {/* 顶部引擎健康与 CIDR 雷达概览卡 */}
            <Box
              sx={{
                p: 1.5,
                borderRadius: 2.25,
                bgcolor: tokens.mutedPanelSurface,
                border: '1px solid',
                borderColor: tokens.panelBorder
              }}
            >
              <Stack spacing={1.25}>
                <Stack direction="row" spacing={0.85} flexWrap="wrap" useFlexGap>
                  <Chip
                    size="small"
                    variant="outlined"
                    icon={<HubIcon sx={{ fontSize: '14px !important' }} />}
                    label={t('nodes.puritySettings.freeSourcesPill', { count: freeSourceCount })}
                    sx={{
                      height: 24,
                      fontSize: 11,
                      fontWeight: 700,
                      color: successTint,
                      bgcolor: withAlpha(successTint, isDark ? 0.14 : 0.08),
                      borderColor: withAlpha(successTint, isDark ? 0.36 : 0.25),
                      '& .MuiChip-icon': { color: 'inherit' }
                    }}
                  />
                  <Chip
                    size="small"
                    variant="outlined"
                    icon={<KeyIcon sx={{ fontSize: '14px !important' }} />}
                    label={t('nodes.puritySettings.activeKeysPill', {
                      active: activeKeyCount,
                      total: providers.length || 6
                    })}
                    sx={{
                      height: 24,
                      fontSize: 11,
                      fontWeight: 700,
                      color: activeKeyCount > 0 ? infoTint : tokens.secondaryText,
                      bgcolor: activeKeyCount > 0 ? withAlpha(infoTint, isDark ? 0.14 : 0.08) : tokens.nestedPanelSurface,
                      borderColor: activeKeyCount > 0 ? withAlpha(infoTint, isDark ? 0.36 : 0.25) : tokens.softBorder,
                      '& .MuiChip-icon': { color: 'inherit' }
                    }}
                  />
                </Stack>

                {/* 本地 CIDR 雷达状态栏 */}
                <Box
                  sx={{
                    p: 1.15,
                    borderRadius: 1.75,
                    bgcolor: tokens.nestedPanelSurface,
                    border: '1px solid',
                    borderColor: tokens.softBorder
                  }}
                >
                  <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
                    <Stack spacing={0.35} sx={{ minWidth: 0, flex: 1 }}>
                      <Stack direction="row" alignItems="center" spacing={0.65}>
                        <Box
                          sx={{
                            width: 8,
                            height: 8,
                            borderRadius: '50%',
                            bgcolor: radarReady ? successTint : warningTint,
                            boxShadow: `0 0 0 3px ${withAlpha(radarReady ? successTint : warningTint, 0.2)}`,
                            flexShrink: 0
                          }}
                        />
                        <RadarIcon sx={{ fontSize: 14.5, color: 'text.secondary' }} />
                        <Typography variant="caption" fontWeight={700} color="text.primary" sx={{ fontSize: 12 }}>
                          {t('nodes.puritySettings.cidrRadarTitle')}
                        </Typography>
                      </Stack>
                      <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, lineHeight: 1.4 }}>
                        {radarReady
                          ? t('nodes.puritySettings.cidrRadarSummary', {
                              lists: cidrRadar?.listCount || 0,
                              ranges: Number(cidrRadar?.totalRanges || 0).toLocaleString(),
                              time: cidrRadar?.lastSyncAt ? formatDateTime(cidrRadar.lastSyncAt) : '-'
                            })
                          : t('nodes.puritySettings.cidrRadarPending')}
                      </Typography>
                    </Stack>

                    <Button
                      size="small"
                      variant="outlined"
                      disabled={refreshingRadar}
                      onClick={handleRefreshRadar}
                      startIcon={refreshingRadar ? <CircularProgress size={13} color="inherit" /> : <SyncIcon sx={{ fontSize: 15 }} />}
                      sx={{
                        ...getNodeActionButtonSx(theme, tokens, theme.palette.primary.main, { variant: 'soft' }),
                        minHeight: 30,
                        px: 1.15,
                        fontSize: 11.5
                      }}
                    >
                      {refreshingRadar ? t('nodes.puritySettings.syncingRadar') : t('nodes.puritySettings.syncRadarButton')}
                    </Button>
                  </Stack>
                </Box>
              </Stack>
            </Box>

            {/* 免焦虑提示条 */}
            <Alert
              severity="info"
              variant="outlined"
              sx={{
                py: 0.45,
                borderRadius: 2,
                '& .MuiAlert-message': { fontSize: 11.5, lineHeight: 1.5 }
              }}
            >
              {t('nodes.puritySettings.optionalHint')}
            </Alert>

            {/* 6 个可选 API Key 槽位卡片 */}
            <Stack spacing={1.15}>
              <Typography variant="caption" fontWeight={700} color="text.secondary" sx={{ fontSize: 11.5, px: 0.25 }}>
                {t('nodes.puritySettings.optionalSlotsHeader', { count: providers.length })}
              </Typography>

              {providers.map((provider) => {
                const draft = keyDrafts[provider.id] || {
                  mode: provider.configured ? 'keep' : 'edit',
                  value: ''
                };
                const isVisible = Boolean(visibleMap[provider.id]);
                const isTesting = Boolean(testingMap[provider.id]);
                const testResult = testResultMap[provider.id] || null;
                const isCleared = draft.mode === 'clear';
                const hasEditedValue = draft.mode === 'edit' && draft.value.trim().length > 0;
                const canTest = hasEditedValue || (draft.mode === 'keep' && Boolean(provider.configured));
                const showClearBtn = (provider.configured && !isCleared) || draft.value.length > 0;

                const statusBadge = isCleared
                  ? { label: t('nodes.puritySettings.statusPendingClear'), tint: warningTint }
                  : hasEditedValue
                    ? { label: t('nodes.puritySettings.statusPendingSave'), tint: infoTint }
                    : provider.configured
                      ? { label: t('nodes.puritySettings.statusEnabled'), tint: successTint }
                      : { label: t('nodes.puritySettings.statusSkipped'), tint: tokens.secondaryText };

                const placeholderText = isCleared
                  ? t('nodes.puritySettings.clearedPlaceholder')
                  : draft.mode === 'keep' && provider.configured
                    ? provider.maskedKey || t('nodes.puritySettings.keepPlaceholder')
                    : t('nodes.puritySettings.emptyPlaceholder');

                return (
                  <Box
                    key={provider.id}
                    sx={{
                      p: 1.35,
                      borderRadius: 2,
                      bgcolor: tokens.mutedPanelSurface,
                      border: '1px solid',
                      borderColor: provider.configured && !isCleared ? withAlpha(successTint, isDark ? 0.34 : 0.25) : tokens.panelBorder
                    }}
                  >
                    <Stack spacing={0.9}>
                      {/* 卡片顶行：名称 + 状态徽章 + 免费申请链接 */}
                      <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.75} flexWrap="wrap" useFlexGap>
                        <Stack direction="row" alignItems="center" spacing={0.75} flexWrap="wrap" useFlexGap>
                          <Typography variant="subtitle2" fontWeight={700} sx={{ fontSize: 13 }}>
                            {provider.name}
                          </Typography>
                          <Chip
                            size="small"
                            variant="outlined"
                            label={statusBadge.label}
                            sx={{
                              height: 19,
                              fontSize: 10,
                              fontWeight: 700,
                              color: statusBadge.tint,
                              bgcolor: withAlpha(statusBadge.tint, isDark ? 0.14 : 0.08),
                              borderColor: withAlpha(statusBadge.tint, isDark ? 0.38 : 0.26)
                            }}
                          />
                        </Stack>

                        {provider.applyUrl && (
                          <Link
                            href={provider.applyUrl}
                            target="_blank"
                            rel="noopener noreferrer"
                            underline="hover"
                            sx={{
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: 0.35,
                              fontSize: 11,
                              fontWeight: 600,
                              color: 'primary.main'
                            }}
                          >
                            <span>{t('nodes.puritySettings.applyFreeKey')}</span>
                            <OpenInNewIcon sx={{ fontSize: 12 }} />
                          </Link>
                        )}
                      </Stack>

                      {provider.quotaHint && (
                        <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11, lineHeight: 1.3 }}>
                          {provider.quotaHint}
                        </Typography>
                      )}

                      {/* 输入框 + 测试 / 清空按钮 */}
                      <Stack direction="row" spacing={0.75} alignItems="center">
                        <TextField
                          fullWidth
                          size="small"
                          type={isVisible ? 'text' : 'password'}
                          value={draft.mode === 'edit' ? draft.value : ''}
                          onChange={(e) => handleKeyInputChange(provider.id, e.target.value)}
                          placeholder={placeholderText}
                          autoComplete="off"
                          InputProps={{
                            sx: { fontFamily: 'monospace', fontSize: 12 },
                            endAdornment: (
                              <InputAdornment position="end">
                                <Tooltip title={isVisible ? t('nodes.puritySettings.hideKey') : t('nodes.puritySettings.showKey')} arrow>
                                  <IconButton size="small" onClick={() => handleToggleVisible(provider.id)} edge="end">
                                    {isVisible ? <VisibilityOffIcon sx={{ fontSize: 16 }} /> : <VisibilityIcon sx={{ fontSize: 16 }} />}
                                  </IconButton>
                                </Tooltip>
                              </InputAdornment>
                            )
                          }}
                          sx={getNodeFieldControlSx(tokens)}
                        />

                        <Tooltip title={t('nodes.puritySettings.testKeyTooltip')} arrow>
                          <span>
                            <Button
                              size="small"
                              variant="outlined"
                              disabled={!canTest || isTesting}
                              onClick={() => handleTestKey(provider)}
                              startIcon={
                                isTesting ? <CircularProgress size={12} color="inherit" /> : <PlayArrowIcon sx={{ fontSize: 14 }} />
                              }
                              sx={{
                                ...getNodeActionButtonSx(theme, tokens, theme.palette.primary.main, { variant: 'soft' }),
                                minHeight: 34,
                                px: 1.05,
                                fontSize: 11.5
                              }}
                            >
                              {t('nodes.puritySettings.testButton')}
                            </Button>
                          </span>
                        </Tooltip>

                        {isCleared ? (
                          <Tooltip title={t('nodes.puritySettings.undoClearTooltip')} arrow>
                            <IconButton
                              size="small"
                              onClick={() => handleRestoreProvider(provider)}
                              sx={{
                                ...getNodeIconButtonSx(theme, tokens, warningTint),
                                width: 34,
                                height: 34,
                                borderRadius: 1.75
                              }}
                            >
                              <RestoreIcon sx={{ fontSize: 16 }} />
                            </IconButton>
                          </Tooltip>
                        ) : (
                          showClearBtn && (
                            <Tooltip title={t('nodes.puritySettings.clearKeyTooltip')} arrow>
                              <IconButton
                                size="small"
                                onClick={() => handleClearProvider(provider)}
                                sx={{
                                  ...getNodeIconButtonSx(theme, tokens, dangerTint),
                                  width: 34,
                                  height: 34,
                                  borderRadius: 1.75
                                }}
                              >
                                <DeleteOutlineIcon sx={{ fontSize: 16 }} />
                              </IconButton>
                            </Tooltip>
                          )
                        )}
                      </Stack>

                      {/* 实时测试结果条 */}
                      {testResult && (
                        <Stack
                          direction="row"
                          alignItems="center"
                          spacing={0.6}
                          sx={{
                            px: 0.9,
                            py: 0.45,
                            borderRadius: 1.35,
                            bgcolor: withAlpha(testResult.valid ? successTint : dangerTint, isDark ? 0.14 : 0.08),
                            border: '1px solid',
                            borderColor: withAlpha(testResult.valid ? successTint : dangerTint, isDark ? 0.36 : 0.25),
                            color: testResult.valid ? successTint : dangerTint
                          }}
                        >
                          {testResult.valid ? (
                            <CheckCircleOutlineIcon sx={{ fontSize: 14, flexShrink: 0 }} />
                          ) : (
                            <ErrorOutlineIcon sx={{ fontSize: 14, flexShrink: 0 }} />
                          )}
                          <Typography variant="caption" sx={{ fontSize: 11, fontWeight: 600, color: 'inherit', wordBreak: 'break-word' }}>
                            {testResult.valid
                              ? t('nodes.puritySettings.testPassResult', {
                                  latency: testResult.latencyMs,
                                  summary: testResult.summary || t('nodes.puritySettings.testPassFallback')
                                })
                              : t('nodes.puritySettings.testFailResult', {
                                  summary: testResult.summary || t('nodes.puritySettings.testFailedGeneric')
                                })}
                          </Typography>
                        </Stack>
                      )}
                    </Stack>
                  </Box>
                );
              })}
            </Stack>
          </Stack>
        )}
      </Box>

      {/* 底部操作栏 */}
      <Box
        sx={{
          px: 2.25,
          py: 1.4,
          borderTop: '1px solid',
          borderColor: tokens.softBorder,
          bgcolor: tokens.headerSurface
        }}
      >
        <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1}>
          <Typography variant="caption" color="text.secondary" sx={{ fontSize: 11.5 }}>
            {dirtyCount > 0 ? t('nodes.puritySettings.unsavedCount', { count: dirtyCount }) : t('nodes.puritySettings.hotReloadHint')}
          </Typography>
          <Stack direction="row" spacing={1}>
            <Button size="small" variant="outlined" color="inherit" onClick={onClose} disabled={saving} sx={{ textTransform: 'none' }}>
              {t('common.cancel')}
            </Button>
            <Button
              size="small"
              variant="contained"
              color="primary"
              disabled={saving || loading || providers.length === 0}
              onClick={handleSave}
              startIcon={saving ? <CircularProgress size={13} color="inherit" /> : <SaveIcon sx={{ fontSize: 15 }} />}
              sx={{ textTransform: 'none', fontWeight: 600, px: 1.75 }}
            >
              {saving ? t('nodes.puritySettings.saving') : t('nodes.puritySettings.saveButton')}
            </Button>
          </Stack>
        </Stack>
      </Box>
    </Drawer>
  );
}

PuritySettingsDrawer.propTypes = {
  open: PropTypes.bool.isRequired,
  onClose: PropTypes.func.isRequired,
  showMessage: PropTypes.func
};
