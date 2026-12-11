import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTheme } from '@mui/material/styles';
import useMediaQuery from '@mui/material/useMediaQuery';
import { useTranslation } from 'react-i18next';
import Alert from '@mui/material/Alert';
import Autocomplete from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Card from '@mui/material/Card';
import CardContent from '@mui/material/CardContent';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import Divider from '@mui/material/Divider';
import FormControlLabel from '@mui/material/FormControlLabel';
import IconButton from '@mui/material/IconButton';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import Switch from '@mui/material/Switch';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import TextField from '@mui/material/TextField';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import AddIcon from '@mui/icons-material/Add';
import DeleteIcon from '@mui/icons-material/Delete';
import EditIcon from '@mui/icons-material/Edit';
import RefreshIcon from '@mui/icons-material/Refresh';
import ShieldOutlinedIcon from '@mui/icons-material/ShieldOutlined';

import { createDecoyRule, deleteDecoyRule, getDecoyOptions, getDecoyRules, updateDecoyRule } from 'api/decoy';
import { getShares } from 'api/shares';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { getReadableTextTokens, getSurfaceTokens } from 'themes/surfaceTokens';
import { withAlpha } from 'utils/colorUtils';
import ConfirmDialog from './ConfirmDialog';
import { DEFAULT_BARE_UAS, formatBareUAs, formatDecoyTargetLabel, formatDecoyTime, parseIpEntries } from './decoyUtils';

const createInitialForm = (options, defaultSubscriptionId = 0, defaultShareId = 0) => {
  const defaultBareUAs = formatBareUAs(options?.defaultBareUAs?.length ? options.defaultBareUAs : DEFAULT_BARE_UAS);
  const scopeType = defaultShareId > 0 ? 'share' : defaultSubscriptionId > 0 ? 'subscription' : 'all';
  return {
    name: '',
    enabled: true,
    priority: 100,
    scopeType,
    subscriptionId: defaultSubscriptionId || 0,
    shareId: defaultShareId || 0,
    matchType: 'ip_cidr',
    ipList: '',
    excludeIpList: '',
    nonChinaOnly: true,
    bareUAs: defaultBareUAs,
    minHitCount: 0,
    targetType: 'groups',
    targetGroups: [],
    targetSubscriptionId: 0,
    updateIntervalHours: 72,
    remark: ''
  };
};

export default function DecoyRulesDialog({ open, onClose, onChanged, showMessage, defaultSubscriptionId = 0, defaultShareId = 0 }) {
  const theme = useTheme();
  const { t } = useTranslation();
  const isMobile = useMediaQuery(theme.breakpoints.down('md'));
  const { isDark } = useResolvedColorScheme();
  const { palette, dialogSurface, dialogSurfaceGradient, mutedPanelSurface, nestedPanelSurface, panelBorder } = getSurfaceTokens(
    theme,
    isDark
  );
  const { primaryText, secondaryText, tertiaryText } = getReadableTextTokens(theme, isDark);

  const [rules, setRules] = useState([]);
  const [options, setOptions] = useState({ groups: [], subscriptions: [], defaultBareUAs: DEFAULT_BARE_UAS });
  const [loading, setLoading] = useState(false);
  const [togglingId, setTogglingId] = useState(null);

  const [formOpen, setFormOpen] = useState(false);
  const [editingRule, setEditingRule] = useState(null);
  const [form, setForm] = useState(() => createInitialForm(null, defaultSubscriptionId, defaultShareId));
  const [formSaving, setFormSaving] = useState(false);
  const [formError, setFormError] = useState('');
  const [shares, setShares] = useState([]);
  const [sharesLoading, setSharesLoading] = useState(false);

  const [deleteTarget, setDeleteTarget] = useState(null);

  const notify = useCallback(
    (msg, severity = 'success') => {
      if (showMessage) showMessage(msg, severity);
    },
    [showMessage]
  );

  const loadData = useCallback(async () => {
    setLoading(true);
    try {
      const [rulesRes, optionsRes] = await Promise.all([getDecoyRules(), getDecoyOptions()]);
      setRules(Array.isArray(rulesRes?.data) ? rulesRes.data : []);
      const opt = optionsRes?.data || {};
      setOptions({
        groups: Array.isArray(opt.groups) ? opt.groups : [],
        subscriptions: Array.isArray(opt.subscriptions) ? opt.subscriptions : [],
        defaultBareUAs: Array.isArray(opt.defaultBareUAs) && opt.defaultBareUAs.length > 0 ? opt.defaultBareUAs : DEFAULT_BARE_UAS
      });
    } catch (error) {
      console.error('Failed to load decoy rules:', error);
      notify(error?.message || t('subscriptions.decoy.messages.loadFailed'), 'error');
    } finally {
      setLoading(false);
    }
  }, [notify, t]);

  useEffect(() => {
    if (open) {
      loadData();
    }
  }, [open, loadData]);

  useEffect(() => {
    if (!formOpen || form.scopeType !== 'share' || !form.subscriptionId) {
      setShares([]);
      return;
    }
    let active = true;
    setSharesLoading(true);
    getShares(form.subscriptionId, 1, 200)
      .then((res) => {
        if (!active) return;
        const list = Array.isArray(res?.data) ? res.data : res?.data?.items || [];
        setShares(list);
      })
      .catch(() => {
        if (active) setShares([]);
      })
      .finally(() => {
        if (active) setSharesLoading(false);
      });
    return () => {
      active = false;
    };
  }, [formOpen, form.scopeType, form.subscriptionId]);

  const groupOptions = useMemo(() => options.groups || [], [options.groups]);
  const subscriptionOptions = useMemo(() => options.subscriptions || [], [options.subscriptions]);

  const openCreateForm = () => {
    setEditingRule(null);
    setForm(createInitialForm(options, defaultSubscriptionId, defaultShareId));
    setFormError('');
    setFormOpen(true);
  };

  const openEditForm = (rule) => {
    setEditingRule(rule);
    setForm({
      name: rule.name || '',
      enabled: Boolean(rule.enabled),
      priority: Number(rule.priority ?? 100),
      scopeType: rule.scopeType || 'all',
      subscriptionId: Number(rule.subscriptionId || 0),
      shareId: Number(rule.shareId || 0),
      matchType: rule.matchType || 'ip_cidr',
      ipList: rule.ipList || '',
      excludeIpList: rule.excludeIpList || '',
      nonChinaOnly: rule.nonChinaOnly !== undefined ? Boolean(rule.nonChinaOnly) : true,
      bareUAs: formatBareUAs(rule.bareUAs),
      minHitCount: Number(rule.minHitCount || 0),
      targetType: rule.targetType || 'groups',
      targetGroups: Array.isArray(rule.targetGroups) ? rule.targetGroups : [],
      targetSubscriptionId: Number(rule.targetSubscriptionId || 0),
      updateIntervalHours: Number(rule.updateIntervalHours || 72),
      remark: rule.remark || ''
    });
    setFormError('');
    setFormOpen(true);
  };

  const handleToggleEnabled = async (rule) => {
    setTogglingId(rule.id);
    try {
      await updateDecoyRule(rule.id, {
        name: rule.name,
        enabled: !rule.enabled,
        priority: Number(rule.priority ?? 100),
        scopeType: rule.scopeType || 'all',
        subscriptionId: Number(rule.subscriptionId || 0),
        shareId: Number(rule.shareId || 0),
        matchType: rule.matchType || 'ip_cidr',
        ipList: rule.ipList || '',
        excludeIpList: rule.excludeIpList || '',
        nonChinaOnly: Boolean(rule.nonChinaOnly),
        bareUAs: formatBareUAs(rule.bareUAs),
        minHitCount: Number(rule.minHitCount || 0),
        targetType: rule.targetType || 'groups',
        targetGroups: Array.isArray(rule.targetGroups) ? rule.targetGroups : [],
        targetSubscriptionId: Number(rule.targetSubscriptionId || 0),
        updateIntervalHours: Number(rule.updateIntervalHours || 72),
        remark: rule.remark || ''
      });
      await loadData();
      onChanged?.();
      notify(t(rule.enabled ? 'subscriptions.decoy.messages.disabled' : 'subscriptions.decoy.messages.enabled'));
    } catch (error) {
      notify(error?.message || t('subscriptions.decoy.messages.saveFailed'), 'error');
    } finally {
      setTogglingId(null);
    }
  };

  const handleSaveForm = async (event) => {
    event.preventDefault();
    setFormError('');

    const trimmedName = form.name.trim();
    if (!trimmedName) {
      setFormError(t('subscriptions.decoy.validation.nameRequired'));
      return;
    }
    if (form.scopeType === 'subscription' && !Number(form.subscriptionId)) {
      setFormError(t('subscriptions.decoy.validation.subscriptionRequired'));
      return;
    }
    if (form.scopeType === 'share' && !Number(form.shareId)) {
      setFormError(t('subscriptions.decoy.validation.shareRequired'));
      return;
    }
    if (form.matchType === 'ip_cidr' && parseIpEntries(form.ipList).length === 0) {
      setFormError(t('subscriptions.decoy.validation.ipListRequired'));
      return;
    }
    if (form.matchType === 'auto_scraper' && !form.bareUAs.trim() && Number(form.minHitCount || 0) <= 0) {
      setFormError(t('subscriptions.decoy.validation.autoConditionRequired'));
      return;
    }
    if (form.targetType === 'groups' && (!Array.isArray(form.targetGroups) || form.targetGroups.length === 0)) {
      setFormError(t('subscriptions.decoy.validation.targetGroupsRequired'));
      return;
    }
    if (form.targetType === 'subscription') {
      const targetSubId = Number(form.targetSubscriptionId || 0);
      if (!targetSubId) {
        setFormError(t('subscriptions.decoy.validation.targetSubscriptionRequired'));
        return;
      }
      if (form.scopeType !== 'all' && Number(form.subscriptionId) > 0 && targetSubId === Number(form.subscriptionId)) {
        setFormError(t('subscriptions.decoy.validation.selfTargetForbidden'));
        return;
      }
    }

    const payload = {
      name: trimmedName,
      enabled: Boolean(form.enabled),
      priority: Number(form.priority || 100),
      scopeType: form.scopeType,
      subscriptionId: form.scopeType === 'all' ? 0 : Number(form.subscriptionId || 0),
      shareId: form.scopeType === 'share' ? Number(form.shareId || 0) : 0,
      matchType: form.matchType,
      ipList: form.matchType === 'ip_cidr' ? form.ipList.trim() : '',
      excludeIpList: form.excludeIpList.trim(),
      nonChinaOnly: form.matchType === 'auto_scraper' ? Boolean(form.nonChinaOnly) : false,
      bareUAs: form.matchType === 'auto_scraper' ? form.bareUAs.trim() : '',
      minHitCount: form.matchType === 'auto_scraper' ? Math.max(0, Number(form.minHitCount || 0)) : 0,
      targetType: form.targetType,
      targetGroups: form.targetType === 'groups' ? form.targetGroups : [],
      targetSubscriptionId: form.targetType === 'subscription' ? Number(form.targetSubscriptionId || 0) : 0,
      updateIntervalHours: Math.max(1, Number(form.updateIntervalHours || 72)),
      remark: form.remark.trim()
    };

    setFormSaving(true);
    try {
      if (editingRule) {
        await updateDecoyRule(editingRule.id, payload);
        notify(t('subscriptions.decoy.messages.updated'));
      } else {
        await createDecoyRule(payload);
        notify(t('subscriptions.decoy.messages.created'));
      }
      setFormOpen(false);
      await loadData();
      onChanged?.();
    } catch (error) {
      setFormError(error?.message || t('subscriptions.decoy.messages.saveFailed'));
    } finally {
      setFormSaving(false);
    }
  };

  const handleConfirmDelete = async () => {
    if (!deleteTarget) return;
    try {
      await deleteDecoyRule(deleteTarget.id);
      setDeleteTarget(null);
      await loadData();
      onChanged?.();
      notify(t('subscriptions.decoy.messages.deleted'));
    } catch (error) {
      notify(error?.message || t('subscriptions.decoy.messages.deleteFailed'), 'error');
    }
  };

  const formatScopeLabel = (rule) => {
    if (rule.scopeType === 'subscription') {
      const sub = subscriptionOptions.find((item) => Number(item.id) === Number(rule.subscriptionId));
      return t('subscriptions.decoy.scopeSubscriptionValue', { name: sub?.name || `#${rule.subscriptionId}` });
    }
    if (rule.scopeType === 'share') {
      return t('subscriptions.decoy.scopeShareValue', { id: rule.shareId });
    }
    return t('subscriptions.decoy.scopeAll');
  };

  const formatMatchSummary = (rule) => {
    if (rule.matchType === 'auto_scraper') {
      const parts = [];
      if (rule.nonChinaOnly) parts.push(t('subscriptions.decoy.nonChinaBadge'));
      const uaText = formatBareUAs(rule.bareUAs);
      if (uaText) parts.push(`UA: ${uaText}`);
      if (Number(rule.minHitCount) > 0) {
        parts.push(t('subscriptions.decoy.minHitSummary', { count: rule.minHitCount }));
      }
      return parts.join(' · ') || '—';
    }
    const entries = parseIpEntries(rule.ipList);
    if (entries.length === 0) return '—';
    if (entries.length <= 2) return entries.join(', ');
    return `${entries.slice(0, 2).join(', ')} (+${entries.length - 2})`;
  };

  const amberMain = theme.palette.warning.main;
  const amberText = isDark ? theme.palette.warning.light : theme.palette.warning.dark;
  const successMain = theme.palette.success.main;
  const successText = isDark ? theme.palette.success.light : theme.palette.success.dark;
  const rowBorder = isDark ? withAlpha(palette.divider, 0.58) : withAlpha(palette.divider, 0.78);

  const renderExcludeChip = (rule) => {
    const excluded = parseIpEntries(rule.excludeIpList);
    if (excluded.length === 0) return null;
    return (
      <Tooltip title={excluded.join(', ')} arrow>
        <Chip
          size="small"
          label={t('subscriptions.decoy.excludeWhitelistBadge', { count: excluded.length })}
          sx={{
            height: 20,
            fontSize: '0.7rem',
            fontWeight: 600,
            bgcolor: withAlpha(successMain, isDark ? 0.22 : 0.12),
            color: successText,
            border: '1px solid',
            borderColor: withAlpha(successMain, 0.38)
          }}
        />
      </Tooltip>
    );
  };

  const dialogPaperSx = {
    borderRadius: isMobile ? 0 : 3,
    overflow: 'hidden',
    bgcolor: dialogSurface,
    backgroundImage: dialogSurfaceGradient,
    border: '1px solid',
    borderColor: panelBorder
  };

  const titleSx = {
    px: 2.5,
    py: 2,
    bgcolor: mutedPanelSurface,
    borderBottom: '1px solid',
    borderColor: panelBorder
  };

  const actionsSx = {
    px: 2.5,
    py: 1.5,
    bgcolor: mutedPanelSurface,
    borderTop: '1px solid',
    borderColor: panelBorder
  };

  return (
    <>
      <Dialog open={open} onClose={onClose} maxWidth="lg" fullWidth fullScreen={isMobile} slotProps={{ paper: { sx: dialogPaperSx } }}>
        <DialogTitle sx={titleSx}>
          <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
            <Stack direction="row" alignItems="center" spacing={1}>
              <ShieldOutlinedIcon sx={{ color: amberMain }} />
              <Typography variant="h5" sx={{ color: primaryText, fontWeight: 700 }}>
                {t('subscriptions.decoy.title')}
              </Typography>
              <Chip
                size="small"
                label={t('subscriptions.decoy.ruleCount', { count: rules.length })}
                sx={{
                  fontWeight: 600,
                  bgcolor: withAlpha(amberMain, isDark ? 0.2 : 0.12),
                  color: amberText,
                  border: '1px solid',
                  borderColor: withAlpha(amberMain, 0.35)
                }}
              />
            </Stack>
            <Stack direction="row" spacing={1} alignItems="center">
              <Tooltip title={t('common.refresh')}>
                <span>
                  <IconButton size="small" onClick={loadData} disabled={loading}>
                    <RefreshIcon fontSize="small" />
                  </IconButton>
                </span>
              </Tooltip>
              <Button variant="contained" size="small" startIcon={<AddIcon />} onClick={openCreateForm}>
                {t('subscriptions.decoy.addRule')}
              </Button>
            </Stack>
          </Stack>
        </DialogTitle>

        <DialogContent sx={{ px: isMobile ? 1.5 : 2.5, py: 2, bgcolor: dialogSurface }}>
          <Stack spacing={2}>
            <Alert severity="info">
              <Stack spacing={0.5}>
                <Typography variant="body2">{t('subscriptions.decoy.scopeNotice')}</Typography>
                <Typography variant="body2">{t('subscriptions.decoy.uaWhitelistNotice')}</Typography>
              </Stack>
            </Alert>

            {loading ? (
              <Box sx={{ display: 'flex', justifyContent: 'center', py: 6 }}>
                <CircularProgress size={28} />
              </Box>
            ) : rules.length === 0 ? (
              <Box
                sx={{
                  py: 6,
                  px: 2,
                  textAlign: 'center',
                  borderRadius: 2,
                  bgcolor: nestedPanelSurface,
                  border: '1px solid',
                  borderColor: rowBorder
                }}
              >
                <ShieldOutlinedIcon sx={{ fontSize: 40, color: tertiaryText, mb: 1 }} />
                <Typography color="text.secondary" sx={{ mb: 2 }}>
                  {t('subscriptions.decoy.empty')}
                </Typography>
                <Button variant="outlined" startIcon={<AddIcon />} onClick={openCreateForm}>
                  {t('subscriptions.decoy.addRule')}
                </Button>
              </Box>
            ) : isMobile ? (
              <Stack spacing={1.5}>
                {rules.map((rule) => (
                  <Card key={rule.id} variant="outlined" sx={{ borderRadius: 2, bgcolor: nestedPanelSurface, borderColor: rowBorder }}>
                    <CardContent sx={{ p: 1.75, '&:last-child': { pb: 1.75 } }}>
                      <Stack spacing={1.25}>
                        <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1}>
                          <Stack direction="row" alignItems="center" spacing={0.75} sx={{ minWidth: 0 }}>
                            <Typography variant="subtitle2" fontWeight={700} noWrap sx={{ color: primaryText }}>
                              {rule.name}
                            </Typography>
                            <Chip size="small" variant="outlined" label={`P${rule.priority}`} sx={{ height: 20, fontSize: '0.7rem' }} />
                          </Stack>
                          <Switch
                            size="small"
                            checked={Boolean(rule.enabled)}
                            disabled={togglingId === rule.id}
                            onChange={() => handleToggleEnabled(rule)}
                          />
                        </Stack>
                        <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                          <Chip size="small" variant="outlined" label={formatScopeLabel(rule)} />
                          <Chip
                            size="small"
                            color={rule.matchType === 'auto_scraper' ? 'secondary' : 'primary'}
                            variant="outlined"
                            label={t(
                              rule.matchType === 'auto_scraper' ? 'subscriptions.decoy.matchAutoScraper' : 'subscriptions.decoy.matchIpCidr'
                            )}
                          />
                          <Chip
                            size="small"
                            label={formatDecoyTargetLabel(rule, subscriptionOptions, t)}
                            sx={{
                              bgcolor: withAlpha(amberMain, isDark ? 0.22 : 0.12),
                              color: amberText,
                              border: '1px solid',
                              borderColor: withAlpha(amberMain, 0.38),
                              fontWeight: 600
                            }}
                          />
                          {renderExcludeChip(rule)}
                        </Stack>
                        <Typography variant="caption" sx={{ color: secondaryText, wordBreak: 'break-all' }}>
                          {formatMatchSummary(rule)}
                        </Typography>
                        <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1}>
                          <Typography variant="caption" sx={{ color: tertiaryText }}>
                            {t('subscriptions.decoy.hitStats', {
                              count: rule.hitCount || 0,
                              hours: rule.updateIntervalHours || 72
                            })}{' '}
                            · {formatDecoyTime(rule.lastHitAt)}
                          </Typography>
                          <Stack direction="row" spacing={0.5}>
                            <IconButton size="small" onClick={() => openEditForm(rule)} aria-label={t('common.edit')}>
                              <EditIcon fontSize="small" />
                            </IconButton>
                            <IconButton size="small" color="error" onClick={() => setDeleteTarget(rule)} aria-label={t('common.delete')}>
                              <DeleteIcon fontSize="small" />
                            </IconButton>
                          </Stack>
                        </Stack>
                      </Stack>
                    </CardContent>
                  </Card>
                ))}
              </Stack>
            ) : (
              <TableContainer
                sx={{
                  borderRadius: 2,
                  bgcolor: nestedPanelSurface,
                  border: '1px solid',
                  borderColor: rowBorder,
                  maxHeight: 520
                }}
              >
                <Table size="small" stickyHeader>
                  <TableHead>
                    <TableRow sx={{ '& .MuiTableCell-root': { bgcolor: mutedPanelSurface, borderColor: rowBorder, fontWeight: 600 } }}>
                      <TableCell>{t('subscriptions.decoy.columns.name')}</TableCell>
                      <TableCell align="center">{t('subscriptions.decoy.columns.enabled')}</TableCell>
                      <TableCell>{t('subscriptions.decoy.columns.scope')}</TableCell>
                      <TableCell>{t('subscriptions.decoy.columns.match')}</TableCell>
                      <TableCell>{t('subscriptions.decoy.columns.target')}</TableCell>
                      <TableCell align="center">{t('subscriptions.decoy.columns.interval')}</TableCell>
                      <TableCell>{t('subscriptions.decoy.columns.hits')}</TableCell>
                      <TableCell align="right">{t('subscriptions.decoy.columns.actions')}</TableCell>
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {rules.map((rule) => (
                      <TableRow key={rule.id} hover sx={{ '& .MuiTableCell-root': { borderColor: rowBorder } }}>
                        <TableCell>
                          <Stack spacing={0.25}>
                            <Stack direction="row" spacing={0.75} alignItems="center">
                              <Typography variant="body2" fontWeight={600} sx={{ color: primaryText }}>
                                {rule.name}
                              </Typography>
                              <Chip size="small" variant="outlined" label={`P${rule.priority}`} sx={{ height: 18, fontSize: '0.68rem' }} />
                            </Stack>
                            {rule.remark && (
                              <Typography variant="caption" sx={{ color: tertiaryText }}>
                                {rule.remark}
                              </Typography>
                            )}
                          </Stack>
                        </TableCell>
                        <TableCell align="center">
                          <Switch
                            size="small"
                            checked={Boolean(rule.enabled)}
                            disabled={togglingId === rule.id}
                            onChange={() => handleToggleEnabled(rule)}
                          />
                        </TableCell>
                        <TableCell>
                          <Chip size="small" variant="outlined" label={formatScopeLabel(rule)} />
                        </TableCell>
                        <TableCell sx={{ maxWidth: 260 }}>
                          <Stack spacing={0.5} alignItems="flex-start">
                            <Stack direction="row" spacing={0.5} alignItems="center" flexWrap="wrap" useFlexGap>
                              <Chip
                                size="small"
                                color={rule.matchType === 'auto_scraper' ? 'secondary' : 'primary'}
                                variant="outlined"
                                label={t(
                                  rule.matchType === 'auto_scraper'
                                    ? 'subscriptions.decoy.matchAutoScraper'
                                    : 'subscriptions.decoy.matchIpCidr'
                                )}
                                sx={{ height: 20, fontSize: '0.7rem' }}
                              />
                              {renderExcludeChip(rule)}
                            </Stack>
                            <Typography variant="caption" sx={{ color: secondaryText, wordBreak: 'break-all' }}>
                              {formatMatchSummary(rule)}
                            </Typography>
                          </Stack>
                        </TableCell>
                        <TableCell>
                          <Chip
                            size="small"
                            label={formatDecoyTargetLabel(rule, subscriptionOptions, t)}
                            sx={{
                              bgcolor: withAlpha(amberMain, isDark ? 0.22 : 0.12),
                              color: amberText,
                              border: '1px solid',
                              borderColor: withAlpha(amberMain, 0.38),
                              fontWeight: 600,
                              maxWidth: 220
                            }}
                          />
                        </TableCell>
                        <TableCell align="center" sx={{ whiteSpace: 'nowrap' }}>
                          <Typography variant="body2" sx={{ color: secondaryText }}>
                            {rule.updateIntervalHours || 72}h
                          </Typography>
                        </TableCell>
                        <TableCell sx={{ whiteSpace: 'nowrap' }}>
                          <Typography variant="body2" fontWeight={600} sx={{ color: primaryText }}>
                            {t('subscriptions.decoy.hitCountLabel', { count: rule.hitCount || 0 })}
                          </Typography>
                          <Typography variant="caption" display="block" sx={{ color: tertiaryText }}>
                            {formatDecoyTime(rule.lastHitAt)}
                          </Typography>
                        </TableCell>
                        <TableCell align="right" sx={{ whiteSpace: 'nowrap' }}>
                          <Tooltip title={t('common.edit')}>
                            <IconButton size="small" onClick={() => openEditForm(rule)}>
                              <EditIcon fontSize="small" />
                            </IconButton>
                          </Tooltip>
                          <Tooltip title={t('common.delete')}>
                            <IconButton size="small" color="error" onClick={() => setDeleteTarget(rule)}>
                              <DeleteIcon fontSize="small" />
                            </IconButton>
                          </Tooltip>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </TableContainer>
            )}
          </Stack>
        </DialogContent>

        <DialogActions sx={actionsSx}>
          <Button onClick={onClose} variant="outlined">
            {t('common.close')}
          </Button>
        </DialogActions>
      </Dialog>

      <Dialog
        open={formOpen}
        onClose={() => !formSaving && setFormOpen(false)}
        maxWidth="sm"
        fullWidth
        fullScreen={isMobile}
        slotProps={{ paper: { sx: dialogPaperSx } }}
      >
        <DialogTitle sx={titleSx}>
          <Typography variant="h5" sx={{ color: primaryText, fontWeight: 700 }}>
            {t(editingRule ? 'subscriptions.decoy.editRule' : 'subscriptions.decoy.addRule')}
          </Typography>
        </DialogTitle>
        <DialogContent sx={{ px: 2.5, py: 2.5, bgcolor: dialogSurface }}>
          <Stack component="form" id="decoy-rule-form" onSubmit={handleSaveForm} spacing={2.25} sx={{ mt: 0.5 }}>
            <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2}>
              <TextField
                fullWidth
                required
                label={t('subscriptions.decoy.form.name')}
                value={form.name}
                onChange={(e) => setForm({ ...form, name: e.target.value })}
                disabled={formSaving}
                slotProps={{ htmlInput: { maxLength: 100 } }}
              />
              <TextField
                label={t('subscriptions.decoy.form.priority')}
                type="number"
                value={form.priority}
                onChange={(e) => setForm({ ...form, priority: e.target.value })}
                disabled={formSaving}
                sx={{ width: { xs: '100%', sm: 130 }, flexShrink: 0 }}
                helperText={t('subscriptions.decoy.form.priorityHint')}
                slotProps={{ htmlInput: { min: 1, max: 9999 } }}
              />
            </Stack>

            <FormControlLabel
              control={
                <Switch checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} disabled={formSaving} />
              }
              label={t('subscriptions.decoy.form.enabled')}
            />

            <Divider />

            <Stack spacing={1.5}>
              <TextField
                select
                label={t('subscriptions.decoy.form.scopeType')}
                value={form.scopeType}
                onChange={(e) => {
                  const nextScope = e.target.value;
                  setForm((prev) => ({
                    ...prev,
                    scopeType: nextScope,
                    subscriptionId: nextScope === 'all' ? 0 : prev.subscriptionId || subscriptionOptions[0]?.id || 0,
                    shareId: nextScope === 'share' ? prev.shareId : 0
                  }));
                }}
                disabled={formSaving}
              >
                <MenuItem value="all">{t('subscriptions.decoy.scopeAll')}</MenuItem>
                <MenuItem value="subscription">{t('subscriptions.decoy.scopeSubscription')}</MenuItem>
                <MenuItem value="share">{t('subscriptions.decoy.scopeShare')}</MenuItem>
              </TextField>

              {(form.scopeType === 'subscription' || form.scopeType === 'share') && (
                <TextField
                  select
                  required
                  label={t('subscriptions.decoy.form.scopeSubscription')}
                  value={form.subscriptionId || ''}
                  onChange={(e) => setForm({ ...form, subscriptionId: Number(e.target.value), shareId: 0 })}
                  disabled={formSaving}
                >
                  {subscriptionOptions.map((sub) => (
                    <MenuItem key={sub.id} value={sub.id}>
                      {sub.name} ({t('subscriptions.decoy.nodeCount', { count: sub.nodeCount || 0 })})
                    </MenuItem>
                  ))}
                </TextField>
              )}

              {form.scopeType === 'share' && (
                <TextField
                  select
                  required
                  label={t('subscriptions.decoy.form.scopeShare')}
                  value={form.shareId || ''}
                  onChange={(e) => setForm({ ...form, shareId: Number(e.target.value) })}
                  disabled={formSaving || sharesLoading || !form.subscriptionId}
                  helperText={sharesLoading ? t('subscriptions.decoy.loadingShares') : undefined}
                >
                  {form.shareId > 0 && !shares.some((item) => Number(item.id) === Number(form.shareId)) && (
                    <MenuItem value={form.shareId}>#{form.shareId}</MenuItem>
                  )}
                  {shares.map((share) => (
                    <MenuItem key={share.id} value={share.id}>
                      {share.name || `#${share.id}`} ({share.token ? `${share.token.slice(0, 8)}...` : `#${share.id}`})
                    </MenuItem>
                  ))}
                </TextField>
              )}
            </Stack>

            <Divider />

            <Stack spacing={1.5}>
              <Typography variant="subtitle2" fontWeight={700} sx={{ color: primaryText }}>
                {t('subscriptions.decoy.form.matchType')}
              </Typography>
              <ToggleButtonGroup
                exclusive
                fullWidth
                size="small"
                color="primary"
                value={form.matchType}
                onChange={(_, value) => {
                  if (value) setForm({ ...form, matchType: value });
                }}
              >
                <ToggleButton value="ip_cidr">{t('subscriptions.decoy.matchIpCidr')}</ToggleButton>
                <ToggleButton value="auto_scraper">{t('subscriptions.decoy.matchAutoScraper')}</ToggleButton>
              </ToggleButtonGroup>

              {form.matchType === 'ip_cidr' ? (
                <TextField
                  label={t('subscriptions.decoy.form.ipList')}
                  value={form.ipList}
                  onChange={(e) => setForm({ ...form, ipList: e.target.value })}
                  multiline
                  minRows={3}
                  required
                  disabled={formSaving}
                  placeholder={'1.2.3.4\n198.51.100.0/24'}
                  helperText={t('subscriptions.decoy.form.ipListHint')}
                />
              ) : (
                <Stack spacing={1.5}>
                  <FormControlLabel
                    control={
                      <Switch
                        checked={form.nonChinaOnly}
                        onChange={(e) => setForm({ ...form, nonChinaOnly: e.target.checked })}
                        disabled={formSaving}
                      />
                    }
                    label={t('subscriptions.decoy.form.nonChinaOnly')}
                  />
                  <TextField
                    label={t('subscriptions.decoy.form.bareUAs')}
                    value={form.bareUAs}
                    onChange={(e) => setForm({ ...form, bareUAs: e.target.value })}
                    multiline
                    minRows={2}
                    disabled={formSaving}
                    helperText={t('subscriptions.decoy.form.bareUAsHint')}
                  />
                  <TextField
                    label={t('subscriptions.decoy.form.minHitCount')}
                    type="number"
                    value={form.minHitCount}
                    onChange={(e) => setForm({ ...form, minHitCount: e.target.value })}
                    disabled={formSaving}
                    slotProps={{ htmlInput: { min: 0, max: 100000 } }}
                    helperText={t('subscriptions.decoy.form.minHitCountHint')}
                  />
                </Stack>
              )}

              <TextField
                label={t('subscriptions.decoy.form.excludeIpList')}
                value={form.excludeIpList}
                onChange={(e) => setForm({ ...form, excludeIpList: e.target.value })}
                multiline
                minRows={2}
                disabled={formSaving}
                placeholder={'185.200.65.84\n10.0.0.0/8'}
                helperText={t('subscriptions.decoy.form.excludeIpListHint')}
              />
            </Stack>

            <Divider />

            <Stack spacing={1.5}>
              <Typography variant="subtitle2" fontWeight={700} sx={{ color: primaryText }}>
                {t('subscriptions.decoy.form.targetType')}
              </Typography>
              <ToggleButtonGroup
                exclusive
                fullWidth
                size="small"
                color="warning"
                value={form.targetType}
                onChange={(_, value) => {
                  if (value) setForm({ ...form, targetType: value });
                }}
              >
                <ToggleButton value="groups">{t('subscriptions.decoy.targetGroupsOption')}</ToggleButton>
                <ToggleButton value="subscription">{t('subscriptions.decoy.targetSubscriptionOption')}</ToggleButton>
              </ToggleButtonGroup>

              {form.targetType === 'groups' ? (
                <Autocomplete
                  multiple
                  options={groupOptions.map((g) => g.name)}
                  value={form.targetGroups}
                  onChange={(_, nextValue) => setForm({ ...form, targetGroups: nextValue })}
                  disabled={formSaving}
                  renderOption={(props, option) => {
                    const { key, ...rest } = props;
                    const groupMeta = groupOptions.find((g) => g.name === option);
                    return (
                      <li key={key} {...rest}>
                        <Stack direction="row" justifyContent="space-between" sx={{ width: '100%' }}>
                          <span>{option}</span>
                          <Typography variant="caption" color="text.secondary">
                            {t('subscriptions.decoy.nodeCount', { count: groupMeta?.count || 0 })}
                          </Typography>
                        </Stack>
                      </li>
                    );
                  }}
                  renderInput={(params) => (
                    <TextField
                      {...params}
                      label={t('subscriptions.decoy.form.targetGroups')}
                      placeholder={t('subscriptions.decoy.form.targetGroupsPlaceholder')}
                    />
                  )}
                />
              ) : (
                <TextField
                  select
                  required
                  label={t('subscriptions.decoy.form.targetSubscription')}
                  value={form.targetSubscriptionId || ''}
                  onChange={(e) => setForm({ ...form, targetSubscriptionId: Number(e.target.value) })}
                  disabled={formSaving}
                >
                  {subscriptionOptions.map((sub) => {
                    const isSelf = form.scopeType !== 'all' && Number(form.subscriptionId) === Number(sub.id);
                    return (
                      <MenuItem key={sub.id} value={sub.id} disabled={isSelf}>
                        {sub.name} ({t('subscriptions.decoy.nodeCount', { count: sub.nodeCount || 0 })})
                        {isSelf ? ` - ${t('subscriptions.decoy.currentSubscriptionSuffix')}` : ''}
                      </MenuItem>
                    );
                  })}
                </TextField>
              )}

              <Alert severity="warning">{t('subscriptions.decoy.form.blackholeFallbackHint')}</Alert>
            </Stack>

            <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2}>
              <TextField
                label={t('subscriptions.decoy.form.updateIntervalHours')}
                type="number"
                value={form.updateIntervalHours}
                onChange={(e) => setForm({ ...form, updateIntervalHours: e.target.value })}
                disabled={formSaving}
                sx={{ width: { xs: '100%', sm: 180 }, flexShrink: 0 }}
                slotProps={{ htmlInput: { min: 1, max: 720 } }}
                helperText={t('subscriptions.decoy.form.updateIntervalHint')}
              />
              <TextField
                fullWidth
                label={t('subscriptions.decoy.form.remark')}
                value={form.remark}
                onChange={(e) => setForm({ ...form, remark: e.target.value })}
                disabled={formSaving}
                slotProps={{ htmlInput: { maxLength: 200 } }}
              />
            </Stack>

            {formError && <Alert severity="error">{formError}</Alert>}
          </Stack>
        </DialogContent>
        <DialogActions sx={actionsSx}>
          <Button onClick={() => setFormOpen(false)} disabled={formSaving}>
            {t('common.cancel')}
          </Button>
          <Button type="submit" form="decoy-rule-form" variant="contained" disabled={formSaving}>
            {formSaving ? t('common.saving') : t('common.save')}
          </Button>
        </DialogActions>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        title={t('subscriptions.decoy.deleteTitle')}
        content={t('subscriptions.decoy.deleteConfirm', { name: deleteTarget?.name || '' })}
        onClose={() => setDeleteTarget(null)}
        onConfirm={handleConfirmDelete}
      />
    </>
  );
}
