import { useRef, useState } from 'react';
import PropTypes from 'prop-types';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Box,
  Button,
  Chip,
  Divider,
  FormControlLabel,
  IconButton,
  MenuItem,
  Stack,
  Switch,
  TextField,
  Tooltip,
  Typography
} from '@mui/material';
import { IconArrowDown, IconArrowUp, IconCheck, IconCopy, IconPlus, IconTrash } from '@tabler/icons-react';
import { distributionAPI } from 'api/distribution';
import { errorText } from './Common';

export default function SettingsPanel({ initial, subscriptions, onSaved }) {
  const { t } = useTranslation();
  const [form, setForm] = useState({
    ...initial,
    fallback_subscription_id: initial.fallback_subscription_id ?? 0,
    free_subscription_id: initial.free_subscription_id ?? 0,
    paid_subscription_id: initial.paid_subscription_id ?? 0,
    free_max_cap_days: initial.free_max_cap_days || 10,
    free_renew_window_days: initial.free_renew_window_days || 3,
    expose_expiry: Boolean(initial.expose_expiry),
    integration_enabled: Boolean(initial.integration_enabled)
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [saved, setSaved] = useState(false);
  const [integrationBusy, setIntegrationBusy] = useState(false);
  const [integrationError, setIntegrationError] = useState('');
  const [integrationNotice, setIntegrationNotice] = useState('');
  const [newSecret, setNewSecret] = useState('');
  const [secretCopied, setSecretCopied] = useState(false);
  const secretInputRef = useRef(null);
  const [notices, setNotices] = useState(() =>
    (initial.expired_messages?.length ? initial.expired_messages : [initial.expired_message, '{portal}']).map((text, id) => ({ id, text }))
  );
  const nextNoticeID = useRef(notices.length);
  const noticeInputs = useRef(new Map());
  const [invalidNotice, setInvalidNotice] = useState(null);
  const editNotices = (next, focusID) => {
    setNotices(next);
    setSaved(false);
    setInvalidNotice(null);
    if (focusID !== undefined) requestAnimationFrame(() => noticeInputs.current.get(focusID)?.focus());
  };
  const field = (name) => ({
    value: form[name] ?? '',
    onChange: (e) => {
      setSaved(false);
      setForm({ ...form, [name]: e.target.value });
    }
  });
  const rotateSecret = async () => {
    setIntegrationBusy(true);
    setIntegrationError('');
    setIntegrationNotice('');
    setSecretCopied(false);
    try {
      const result = await distributionAPI.rotateIntegrationSecret();
      const nextEnabled = Boolean(result.data?.integration_enabled ?? true);
      setNewSecret(result.data?.secret || '');
      setForm((prev) => ({ ...prev, integration_enabled: nextEnabled }));
      onSaved({ ...initial, integration_enabled: nextEnabled });
      setIntegrationNotice(t('distribution.integrationSecretRotated'));
    } catch (err) {
      setIntegrationError(errorText(err, t));
    } finally {
      setIntegrationBusy(false);
    }
  };
  const disableSecret = async () => {
    setIntegrationBusy(true);
    setIntegrationError('');
    setIntegrationNotice('');
    setSecretCopied(false);
    try {
      await distributionAPI.disableIntegrationSecret();
      setNewSecret('');
      setForm((prev) => ({ ...prev, integration_enabled: false }));
      onSaved({ ...initial, integration_enabled: false });
      setIntegrationNotice(t('distribution.integrationSecretDisabled'));
    } catch (err) {
      setIntegrationError(errorText(err, t));
    } finally {
      setIntegrationBusy(false);
    }
  };
  const copySecret = async () => {
    if (!newSecret) return;
    try {
      await navigator.clipboard.writeText(newSecret);
      setSecretCopied(true);
    } catch {
      secretInputRef.current?.focus();
      secretInputRef.current?.select();
      setSecretCopied(false);
    }
  };
  const submit = async (event) => {
    event.preventDefault();
    const invalid = notices.find(({ text }) => !text.trim() || [...text.trim()].length > 200 || /[\p{Cc}\u2028\u2029]/u.test(text));
    if (invalid) {
      setInvalidNotice(invalid.id);
      noticeInputs.current.get(invalid.id)?.focus();
      return;
    }
    setBusy(true);
    setError('');
    setSaved(false);
    try {
      const data = {
        ...form,
        expired_messages: notices.map(({ text }) => text.trim()),
        trial_days: Number(form.trial_days),
        free_days: Number(form.free_days),
        cycle_days: Number(form.cycle_days),
        region_limit: Number(form.region_limit ?? 2),
        fallback_subscription_id: Number(form.fallback_subscription_id || 0),
        free_subscription_id: Number(form.free_subscription_id || 0),
        paid_subscription_id: Number(form.paid_subscription_id || 0),
        free_max_cap_days: Number(form.free_max_cap_days || 10),
        free_renew_window_days: Number(form.free_renew_window_days || 3),
        expose_expiry: Boolean(form.expose_expiry)
      };
      await distributionAPI.saveSettings(data);
      onSaved(data);
      setSaved(true);
    } catch (err) {
      setError(errorText(err, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Box component="form" onSubmit={submit} sx={{ maxWidth: 640 }}>
      <Stack spacing={3}>
        <Box>
          <Typography variant="h4" component="h2" sx={{ mb: 1 }}>
            {t('distribution.settings')}
          </Typography>
          <Typography color="text.secondary">{t('distribution.settingsHint')}</Typography>
        </Box>
        <TextField label={t('distribution.domain')} {...field('domain')} helperText={t('distribution.domainHint')} />
        <TextField label={t('distribution.portalURL')} {...field('portal_url')} type="url" helperText={t('distribution.portalURLHint')} />
        <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2}>
          {['trial_days', 'free_days', 'cycle_days'].map((name) => (
            <TextField
              key={name}
              fullWidth
              label={t(`distribution.${name}`)}
              type="number"
              {...field(name)}
              required
              slotProps={{ htmlInput: { min: 1, max: 365 } }}
            />
          ))}
        </Stack>
        <TextField
          label={t('distribution.cycleAnchor')}
          value={form.cycle_anchor?.slice(0, 16) || ''}
          type="datetime-local"
          onChange={(e) => {
            if (e.target.value) {
              setSaved(false);
              setForm({ ...form, cycle_anchor: `${e.target.value}:00Z` });
            }
          }}
          slotProps={{ inputLabel: { shrink: true } }}
          helperText={t('distribution.cycleAnchorHint')}
          required
        />
        <Divider />
        <Stack component="section" aria-labelledby="dual-pool-heading" spacing={2}>
          <Box>
            <Typography id="dual-pool-heading" component="h3" variant="h5">
              {t('distribution.dualPoolTitle')}
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mt: 0.5 }}>
              {t('distribution.dualPoolHint')}
            </Typography>
          </Box>
          <TextField
            select
            label={t('distribution.freeSubscriptionPool')}
            {...field('free_subscription_id')}
            value={form.free_subscription_id ?? 0}
            disabled={busy}
            helperText={t('distribution.freeSubscriptionPoolHint')}
          >
            <MenuItem value={0}>{t('distribution.noAutoSwitch')}</MenuItem>
            {Number(form.free_subscription_id) > 0 && !subscriptions.some((s) => s.ID === Number(form.free_subscription_id)) && (
              <MenuItem value={Number(form.free_subscription_id)}>#{form.free_subscription_id}</MenuItem>
            )}
            {subscriptions.map((s) => (
              <MenuItem key={s.ID} value={s.ID}>
                {s.Name}
              </MenuItem>
            ))}
          </TextField>
          <TextField
            select
            label={t('distribution.paidSubscriptionPool')}
            {...field('paid_subscription_id')}
            value={form.paid_subscription_id ?? 0}
            disabled={busy}
            helperText={t('distribution.paidSubscriptionPoolHint')}
          >
            <MenuItem value={0}>{t('distribution.noAutoSwitch')}</MenuItem>
            {Number(form.paid_subscription_id) > 0 && !subscriptions.some((s) => s.ID === Number(form.paid_subscription_id)) && (
              <MenuItem value={Number(form.paid_subscription_id)}>#{form.paid_subscription_id}</MenuItem>
            )}
            {subscriptions.map((s) => (
              <MenuItem key={s.ID} value={s.ID}>
                {s.Name}
              </MenuItem>
            ))}
          </TextField>
        </Stack>
        <Stack component="section" aria-labelledby="free-gacha-rules-heading" spacing={2}>
          <Box>
            <Typography id="free-gacha-rules-heading" component="h3" variant="h5">
              {t('distribution.freeGachaRulesTitle')}
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mt: 0.5 }}>
              {t('distribution.freeGachaRulesHint')}
            </Typography>
          </Box>
          <Stack direction={{ xs: 'column', sm: 'row' }} spacing={2}>
            <TextField
              fullWidth
              label={t('distribution.freeMaxCapDays')}
              type="number"
              {...field('free_max_cap_days')}
              value={form.free_max_cap_days ?? 10}
              required
              disabled={busy}
              slotProps={{ htmlInput: { min: 1, max: 30 } }}
              helperText={t('distribution.freeMaxCapDaysHint')}
            />
            <TextField
              fullWidth
              label={t('distribution.freeRenewWindowDays')}
              type="number"
              {...field('free_renew_window_days')}
              value={form.free_renew_window_days ?? 3}
              required
              disabled={busy}
              slotProps={{ htmlInput: { min: 1, max: 30 } }}
              helperText={t('distribution.freeRenewWindowDaysHint', { days: form.free_renew_window_days || 3 })}
            />
          </Stack>
        </Stack>
        <Box>
          <FormControlLabel
            control={
              <Switch
                checked={Boolean(form.expose_expiry)}
                onChange={(e) => {
                  setSaved(false);
                  setForm({ ...form, expose_expiry: e.target.checked });
                }}
                disabled={busy}
              />
            }
            label={t('distribution.exposeExpiry')}
          />
          <Typography variant="body2" color="text.secondary" sx={{ ml: 6 }}>
            {t('distribution.exposeExpiryHint')}
          </Typography>
        </Box>
        <Divider />
        <TextField
          select
          label={t('distribution.fallbackSubscription')}
          {...field('fallback_subscription_id')}
          value={form.fallback_subscription_id ?? 0}
          helperText={t('distribution.fallbackHint')}
        >
          <MenuItem value={0}>{t('distribution.noticeOnly')}</MenuItem>
          {subscriptions.map((s) => (
            <MenuItem key={s.ID} value={s.ID}>
              {s.Name}
            </MenuItem>
          ))}
        </TextField>
        <Stack component="section" aria-labelledby="expiry-notices-heading" spacing={2}>
          <Box>
            <Typography id="expiry-notices-heading" component="h3" variant="h5">
              {t('distribution.expiredNotices', { count: notices.length })}
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
              {t('distribution.expiredNoticesHint')}
            </Typography>
          </Box>
          {notices.map((notice, index) => (
            <Stack key={notice.id} direction={{ xs: 'column', sm: 'row' }} spacing={1} alignItems={{ sm: 'flex-start' }}>
              <TextField
                fullWidth
                label={t('distribution.noticeNode', { number: index + 1 })}
                value={notice.text}
                inputRef={(element) => {
                  if (element) noticeInputs.current.set(notice.id, element);
                  else noticeInputs.current.delete(notice.id);
                }}
                onChange={(event) => editNotices(notices.map((row) => (row.id === notice.id ? { ...row, text: event.target.value } : row)))}
                disabled={busy}
                required
                error={invalidNotice === notice.id}
                helperText={invalidNotice === notice.id ? t('distribution.noticeValidation') : undefined}
              />
              <Stack direction="row" spacing={1} sx={{ alignSelf: { xs: 'flex-end', sm: 'auto' } }}>
                {[
                  ['moveNoticeUp', IconArrowUp, index === 0, -1],
                  ['moveNoticeDown', IconArrowDown, index === notices.length - 1, 1],
                  ['removeNotice', IconTrash, notices.length === 1, 0]
                ].map(([key, ActionIcon, disabled, offset]) => (
                  <Tooltip key={key} title={t(`distribution.${key}`, { number: index + 1 })}>
                    <span>
                      <IconButton
                        aria-label={t(`distribution.${key}`, { number: index + 1 })}
                        disabled={busy || disabled}
                        sx={{ width: { xs: 44, sm: 40 }, height: { xs: 44, sm: 40 }, color: 'text.secondary' }}
                        onClick={() => {
                          const next = [...notices];
                          if (offset) {
                            [next[index], next[index + offset]] = [next[index + offset], next[index]];
                            editNotices(next, notice.id);
                          } else {
                            next.splice(index, 1);
                            editNotices(next, next[Math.min(index, next.length - 1)].id);
                          }
                        }}
                      >
                        <ActionIcon size={20} aria-hidden="true" />
                      </IconButton>
                    </span>
                  </Tooltip>
                ))}
              </Stack>
            </Stack>
          ))}
          <Button
            variant="outlined"
            startIcon={<IconPlus size={16} aria-hidden="true" />}
            disabled={busy || notices.length >= 10}
            sx={{ alignSelf: 'flex-start' }}
            onClick={() => {
              const id = nextNoticeID.current++;
              editNotices([...notices, { id, text: '' }], id);
            }}
          >
            {t('distribution.addNotice')}
          </Button>
        </Stack>
        <TextField
          select
          label={t('distribution.regionLimit')}
          {...field('region_limit')}
          value={form.region_limit ?? 2}
          disabled={busy}
          helperText={t('distribution.regionLimitHint')}
        >
          {[1, 2].map((limit) => (
            <MenuItem key={limit} value={limit}>
              {t('distribution.regionLimitOption', { count: limit })}
            </MenuItem>
          ))}
        </TextField>
        <Stack spacing={1}>
          <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
            <Typography component="h3" variant="subtitle2">
              {t('distribution.allowedUA')}
            </Typography>
            <Chip size="small" color="primary" variant="outlined" label={t('distribution.uaGlobalScopeBadge')} />
          </Stack>
          <TextField
            label={t('distribution.allowedUA')}
            {...field('allowed_ua')}
            multiline
            minRows={3}
            required
            helperText={t('distribution.uaHint')}
            slotProps={{ htmlInput: { maxLength: 2000 } }}
          />
        </Stack>
        <Alert severity="info">{t('distribution.cityPolicyHint', { limit: form.region_limit ?? 2 })}</Alert>
        {error && <Alert severity="error">{error}</Alert>}
        {saved && (
          <Alert severity="success" role="status">
            {t('distribution.saved')}
          </Alert>
        )}
        <Button type="submit" variant="contained" disabled={busy} sx={{ alignSelf: 'flex-start' }}>
          {t(busy ? 'distribution.saving' : 'distribution.save')}
        </Button>
        <Divider />
        <Stack component="section" aria-labelledby="integration-secret-heading" spacing={2}>
          <Stack direction="row" spacing={1.5} alignItems="center" flexWrap="wrap" useFlexGap>
            <Typography id="integration-secret-heading" component="h3" variant="h5">
              {t('distribution.integrationSecretTitle')}
            </Typography>
            <Chip
              size="small"
              color={form.integration_enabled ? 'success' : 'default'}
              variant={form.integration_enabled ? 'filled' : 'outlined'}
              label={t(form.integration_enabled ? 'distribution.integrationEnabled' : 'distribution.integrationDisabled')}
            />
          </Stack>
          <Typography variant="body2" color="text.secondary">
            {t('distribution.integrationSecretHint')}
          </Typography>
          <Stack direction="row" spacing={1.5} flexWrap="wrap" useFlexGap>
            <Button type="button" variant="outlined" onClick={rotateSecret} disabled={busy || integrationBusy}>
              {t(form.integration_enabled ? 'distribution.rotateIntegrationSecret' : 'distribution.generateIntegrationSecret')}
            </Button>
            <Button
              type="button"
              variant="outlined"
              color="error"
              onClick={disableSecret}
              disabled={busy || integrationBusy || !form.integration_enabled}
            >
              {t('distribution.disableIntegrationSecret')}
            </Button>
          </Stack>
          {newSecret && (
            <Stack
              spacing={1.5}
              sx={{ p: 2, borderRadius: 1.5, border: '1px solid', borderColor: 'warning.main', bgcolor: 'background.default' }}
            >
              <Alert severity="warning">{t('distribution.integrationSecretOnceWarning')}</Alert>
              <TextField
                inputRef={secretInputRef}
                label={t('distribution.integrationSecretLabel')}
                value={newSecret}
                fullWidth
                slotProps={{ input: { readOnly: true, sx: { fontFamily: 'monospace' } } }}
              />
              <Button
                type="button"
                variant="contained"
                size="small"
                startIcon={secretCopied ? <IconCheck size={16} aria-hidden="true" /> : <IconCopy size={16} aria-hidden="true" />}
                onClick={copySecret}
                sx={{ alignSelf: 'flex-start' }}
              >
                {t(secretCopied ? 'distribution.copied' : 'distribution.copyIntegrationSecret')}
              </Button>
            </Stack>
          )}
          {integrationError && <Alert severity="error">{integrationError}</Alert>}
          {integrationNotice && (
            <Alert severity="success" role="status">
              {integrationNotice}
            </Alert>
          )}
        </Stack>
      </Stack>
    </Box>
  );
}
SettingsPanel.propTypes = {
  initial: PropTypes.object.isRequired,
  subscriptions: PropTypes.array.isRequired,
  onSaved: PropTypes.func.isRequired
};
