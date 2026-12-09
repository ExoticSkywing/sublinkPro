import { useEffect, useMemo, useState } from 'react';
import { useTheme } from '@mui/material/styles';
import { useTranslation } from 'react-i18next';
import Alert from '@mui/material/Alert';
import Autocomplete from '@mui/material/Autocomplete';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import MenuItem from '@mui/material/MenuItem';
import Popover from '@mui/material/Popover';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';
import Typography from '@mui/material/Typography';
import ClearIcon from '@mui/icons-material/Clear';
import ShieldOutlinedIcon from '@mui/icons-material/ShieldOutlined';

import { quickAssignDecoy, quickRemoveDecoy } from 'api/decoy';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { getReadableTextTokens, getSurfaceTokens } from 'themes/surfaceTokens';
import { withAlpha } from 'utils/colorUtils';
import { formatDecoyTargetLabel, parseIpEntries } from './decoyUtils';

export default function QuickDecoyPopover({
  open,
  anchorEl,
  onClose,
  ip = '',
  client = '',
  region = '',
  subscriptionId = 0,
  shareId = 0,
  existingIpRules = [],
  options = { groups: [], subscriptions: [] },
  replaceExisting = false,
  onAssigned,
  showMessage
}) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const { palette, dialogSurface, dialogSurfaceGradient, panelBorder } = getSurfaceTokens(theme, isDark);
  const { primaryText, secondaryText } = getReadableTextTokens(theme, isDark);

  const defaultScope = shareId > 0 ? 'share' : subscriptionId > 0 ? 'subscription' : 'all';
  const hasExistingRules = existingIpRules.length > 0;

  const [mode, setMode] = useState('new_rule');
  const [ruleId, setRuleId] = useState(0);
  const [scopeType, setScopeType] = useState(defaultScope);
  const [targetType, setTargetType] = useState('groups');
  const [targetGroups, setTargetGroups] = useState([]);
  const [targetSubscriptionId, setTargetSubscriptionId] = useState(0);
  const [updateIntervalHours, setUpdateIntervalHours] = useState(72);
  const [name, setName] = useState('');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!open) return;
    const nextScope = shareId > 0 ? 'share' : subscriptionId > 0 ? 'subscription' : 'all';
    setMode(!replaceExisting && existingIpRules.length > 0 ? 'append_rule' : 'new_rule');
    setRuleId(existingIpRules[0]?.id || 0);
    setScopeType(nextScope);
    setTargetType('groups');
    setTargetGroups([]);
    setTargetSubscriptionId(0);
    setUpdateIntervalHours(72);
    setName(ip ? t('subscriptions.decoy.quick.defaultRuleName', { ip }) : '');
    setError('');
  }, [open, ip, replaceExisting, existingIpRules, subscriptionId, shareId, t]);

  const groupOptions = useMemo(() => options?.groups || [], [options?.groups]);
  const subscriptionOptions = useMemo(() => options?.subscriptions || [], [options?.subscriptions]);

  const handleSubmit = async (event) => {
    event.preventDefault();
    setError('');

    if (!ip) {
      setError(t('subscriptions.decoy.validation.ipListRequired'));
      return;
    }

    if (mode === 'append_rule' && !Number(ruleId)) {
      setError(t('subscriptions.decoy.validation.selectRuleRequired'));
      return;
    }

    if (mode === 'new_rule' && targetType === 'groups' && (!Array.isArray(targetGroups) || targetGroups.length === 0)) {
      setError(t('subscriptions.decoy.validation.targetGroupsRequired'));
      return;
    }

    if (mode === 'new_rule' && targetType === 'subscription') {
      const targetSubId = Number(targetSubscriptionId || 0);
      if (!targetSubId) {
        setError(t('subscriptions.decoy.validation.targetSubscriptionRequired'));
        return;
      }
      if (scopeType !== 'all' && Number(subscriptionId) > 0 && targetSubId === Number(subscriptionId)) {
        setError(t('subscriptions.decoy.validation.selfTargetForbidden'));
        return;
      }
    }

    setSaving(true);
    try {
      if (replaceExisting) {
        await quickRemoveDecoy({
          ip,
          subscriptionId: Number(subscriptionId || 0),
          shareId: Number(shareId || 0)
        });
      }

      const payload =
        mode === 'append_rule'
          ? {
              ip,
              mode: 'append_rule',
              ruleId: Number(ruleId),
              scopeType,
              subscriptionId: scopeType === 'all' ? 0 : Number(subscriptionId || 0),
              shareId: scopeType === 'share' ? Number(shareId || 0) : 0
            }
          : {
              ip,
              mode: 'new_rule',
              ruleId: 0,
              scopeType,
              subscriptionId: scopeType === 'all' ? 0 : Number(subscriptionId || 0),
              shareId: scopeType === 'share' ? Number(shareId || 0) : 0,
              targetType,
              targetGroups: targetType === 'groups' ? targetGroups : [],
              targetSubscriptionId: targetType === 'subscription' ? Number(targetSubscriptionId || 0) : 0,
              updateIntervalHours: Math.max(1, Number(updateIntervalHours || 72)),
              name: name.trim() || t('subscriptions.decoy.quick.defaultRuleName', { ip })
            };

      await quickAssignDecoy(payload);
      showMessage?.(t(replaceExisting ? 'subscriptions.decoy.messages.targetSwitched' : 'subscriptions.decoy.messages.assigned', { ip }));
      onAssigned?.();
      onClose();
    } catch (err) {
      setError(err?.message || t('subscriptions.decoy.messages.assignFailed'));
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover
      open={open}
      anchorEl={anchorEl}
      onClose={() => !saving && onClose()}
      anchorOrigin={{ vertical: 'bottom', horizontal: 'right' }}
      transformOrigin={{ vertical: 'top', horizontal: 'right' }}
      slotProps={{
        paper: {
          sx: {
            mt: 0.75,
            p: 2,
            width: { xs: 'calc(100vw - 32px)', sm: 380 },
            maxWidth: 420,
            borderRadius: 2.5,
            bgcolor: dialogSurface,
            backgroundImage: dialogSurfaceGradient,
            border: '1px solid',
            borderColor: panelBorder,
            boxShadow: isDark ? `0 14px 34px ${withAlpha(theme.palette.common.black, 0.5)}` : '0 10px 28px rgba(0,0,0,0.14)'
          }
        }
      }}
    >
      <Stack component="form" onSubmit={handleSubmit} spacing={1.75}>
        <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1}>
          <Stack direction="row" alignItems="center" spacing={0.75}>
            <ShieldOutlinedIcon sx={{ fontSize: 18, color: theme.palette.warning.main }} />
            <Typography variant="subtitle2" fontWeight={700} sx={{ color: primaryText }}>
              {t(replaceExisting ? 'subscriptions.decoy.quick.switchTitle' : 'subscriptions.decoy.quick.title')}
            </Typography>
          </Stack>
          <IconButton size="small" onClick={onClose} disabled={saving} aria-label={t('common.close')}>
            <ClearIcon fontSize="small" />
          </IconButton>
        </Stack>

        <Stack direction="row" spacing={0.75} alignItems="center" flexWrap="wrap" useFlexGap>
          <Chip
            size="small"
            label={ip}
            sx={{
              fontFamily: 'monospace',
              fontWeight: 600,
              bgcolor: withAlpha(palette.primary.main, isDark ? 0.16 : 0.08),
              color: palette.primary.main
            }}
          />
          {client && <Chip size="small" variant="outlined" label={client} sx={{ maxWidth: 160 }} />}
          {region && (
            <Typography variant="caption" sx={{ color: secondaryText }}>
              {region}
            </Typography>
          )}
        </Stack>

        {hasExistingRules && (
          <ToggleButtonGroup
            exclusive
            fullWidth
            size="small"
            color="primary"
            value={mode}
            onChange={(_, nextMode) => {
              if (nextMode) setMode(nextMode);
            }}
          >
            <ToggleButton value="append_rule">{t('subscriptions.decoy.quick.appendExisting')}</ToggleButton>
            <ToggleButton value="new_rule">{t('subscriptions.decoy.quick.createNew')}</ToggleButton>
          </ToggleButtonGroup>
        )}

        {mode === 'append_rule' && hasExistingRules ? (
          <TextField
            select
            size="small"
            label={t('subscriptions.decoy.quick.selectRule')}
            value={ruleId || ''}
            onChange={(e) => setRuleId(Number(e.target.value))}
            disabled={saving}
            required
          >
            {existingIpRules.map((rule) => (
              <MenuItem key={rule.id} value={rule.id}>
                {rule.name} · {formatDecoyTargetLabel(rule, subscriptionOptions, t)} ({parseIpEntries(rule.ipList).length} IP)
              </MenuItem>
            ))}
          </TextField>
        ) : (
          <Stack spacing={1.5}>
            <TextField
              select
              size="small"
              label={t('subscriptions.decoy.form.scopeType')}
              value={scopeType}
              onChange={(e) => setScopeType(e.target.value)}
              disabled={saving}
            >
              {shareId > 0 && <MenuItem value="share">{t('subscriptions.decoy.quick.scopeCurrentShare')}</MenuItem>}
              {subscriptionId > 0 && <MenuItem value="subscription">{t('subscriptions.decoy.quick.scopeCurrentSub')}</MenuItem>}
              <MenuItem value="all">{t('subscriptions.decoy.scopeAll')}</MenuItem>
            </TextField>

            <ToggleButtonGroup
              exclusive
              fullWidth
              size="small"
              color="warning"
              value={targetType}
              onChange={(_, nextTarget) => {
                if (nextTarget) setTargetType(nextTarget);
              }}
            >
              <ToggleButton value="groups">{t('subscriptions.decoy.targetGroupsOption')}</ToggleButton>
              <ToggleButton value="subscription">{t('subscriptions.decoy.targetSubscriptionOption')}</ToggleButton>
            </ToggleButtonGroup>

            {targetType === 'groups' ? (
              <Autocomplete
                multiple
                size="small"
                options={groupOptions.map((g) => g.name)}
                value={targetGroups}
                onChange={(_, value) => setTargetGroups(value)}
                disabled={saving}
                renderOption={(props, option) => {
                  const { key, ...rest } = props;
                  const meta = groupOptions.find((g) => g.name === option);
                  return (
                    <li key={key} {...rest}>
                      <Stack direction="row" justifyContent="space-between" sx={{ width: '100%' }}>
                        <span>{option}</span>
                        <Typography variant="caption" color="text.secondary">
                          {t('subscriptions.decoy.nodeCount', { count: meta?.count || 0 })}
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
                size="small"
                required
                label={t('subscriptions.decoy.form.targetSubscription')}
                value={targetSubscriptionId || ''}
                onChange={(e) => setTargetSubscriptionId(Number(e.target.value))}
                disabled={saving}
              >
                {subscriptionOptions.map((sub) => {
                  const isSelf = scopeType !== 'all' && Number(subscriptionId) === Number(sub.id);
                  return (
                    <MenuItem key={sub.id} value={sub.id} disabled={isSelf}>
                      {sub.name} ({t('subscriptions.decoy.nodeCount', { count: sub.nodeCount || 0 })})
                      {isSelf ? ` - ${t('subscriptions.decoy.currentSubscriptionSuffix')}` : ''}
                    </MenuItem>
                  );
                })}
              </TextField>
            )}

            <Stack direction="row" spacing={1}>
              <TextField
                size="small"
                fullWidth
                label={t('subscriptions.decoy.form.name')}
                value={name}
                onChange={(e) => setName(e.target.value)}
                disabled={saving}
              />
              <TextField
                size="small"
                type="number"
                label={t('subscriptions.decoy.form.updateIntervalShort')}
                value={updateIntervalHours}
                onChange={(e) => setUpdateIntervalHours(e.target.value)}
                disabled={saving}
                sx={{ width: 96, flexShrink: 0 }}
                slotProps={{ htmlInput: { min: 1, max: 720 } }}
              />
            </Stack>

            <Typography variant="caption" sx={{ color: secondaryText }}>
              {t('subscriptions.decoy.form.blackholeFallbackHint')}
            </Typography>
          </Stack>
        )}

        {error && <Alert severity="error">{error}</Alert>}

        <Stack direction="row" justifyContent="flex-end" spacing={1}>
          <Button size="small" onClick={onClose} disabled={saving}>
            {t('common.cancel')}
          </Button>
          <Button type="submit" size="small" variant="contained" color="warning" disabled={saving}>
            {saving ? t('common.saving') : t('subscriptions.decoy.quick.confirm')}
          </Button>
        </Stack>
      </Stack>
    </Popover>
  );
}
