import { useEffect, useRef, useState } from 'react';
import PropTypes from 'prop-types';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Box,
  Button,
  Checkbox,
  Chip,
  Divider,
  FormControlLabel,
  MenuItem,
  Stack,
  TextField,
  Tooltip,
  Typography
} from '@mui/material';
import { distributionAPI } from 'api/distribution';
import { BusinessDialog, credentialState, dateText, errorText, StatusChip, subscriptionURL } from './Common';
import { VisitResultChip } from './Common';

export default function CredentialDialog({ credential, settings, subscriptions, onClose, onSaved }) {
  const { t } = useTranslation();
  const [row, setRow] = useState(credential);
  const [visits, setVisits] = useState([]);
  const [stats, setStats] = useState(null);
  const [accessGrants, setAccessGrants] = useState([]);
  const [grantIP, setGrantIP] = useState('');
  const [grantExpires, setGrantExpires] = useState('');
  const [grantReason, setGrantReason] = useState('');
  const [grantBusy, setGrantBusy] = useState(false);
  const [grantLoading, setGrantLoading] = useState(false);
  const [grantError, setGrantError] = useState('');
  const [grantNotice, setGrantNotice] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [copyStatus, setCopyStatus] = useState('');
  const linkRef = useRef(null);
  const [name, setName] = useState(credential.name);
  const [subscriptionId, setSubscriptionId] = useState(credential.subscription_id);
  const [state, setState] = useState(credential.status);
  const [permanent, setPermanent] = useState(credential.permanent);
  const [expires, setExpires] = useState(credential.expires_at?.slice(0, 16) || '');
  const [rotate, setRotate] = useState(false);
  const readOnly = busy || grantBusy || row.status === 'revoked';
  const copyLink = async () => {
    setCopyStatus('');
    try {
      await navigator.clipboard.writeText(subscriptionURL(row.token, settings));
      setCopyStatus('success');
    } catch {
      linkRef.current?.focus();
      linkRef.current?.select();
      setCopyStatus('error');
    }
  };
  useEffect(() => {
    distributionAPI
      .list('visits', { credential_id: credential.id, size: 20 })
      .then((r) => setVisits(r.data.items))
      .catch((err) => setError(errorText(err, t)));
    distributionAPI
      .visitStats({ credential_id: credential.id })
      .then((r) => setStats(r.data))
      .catch(() => {});
    setGrantLoading(true);
    distributionAPI
      .listAccessGrants(credential.id)
      .then((r) => setAccessGrants(r.data?.items || []))
      .catch((err) => setGrantError(errorText(err, t)))
      .finally(() => setGrantLoading(false));
  }, [credential.id, t]);
  const createAccessGrant = async (event) => {
    event.preventDefault();
    const ip = grantIP.trim();
    if (!ip || !grantExpires) {
      setGrantError(t('distribution.accessGrantValidation'));
      return;
    }
    setGrantBusy(true);
    setGrantError('');
    setGrantNotice('');
    try {
      await distributionAPI.createAccessGrant(row.id, {
        ip,
        expires_at: `${grantExpires}:00Z`,
        reason: grantReason.trim()
      });
      const result = await distributionAPI.listAccessGrants(row.id);
      setAccessGrants(result.data?.items || []);
      setGrantIP('');
      setGrantExpires('');
      setGrantReason('');
      setGrantNotice(t('distribution.accessGrantCreated'));
    } catch (err) {
      setGrantError(errorText(err, t));
    } finally {
      setGrantBusy(false);
    }
  };
  const revokeAccessGrant = async (grantId) => {
    setGrantBusy(true);
    setGrantError('');
    setGrantNotice('');
    try {
      await distributionAPI.revokeAccessGrant(row.id, grantId);
      setAccessGrants((items) => items.map((item) => (item.id === grantId ? { ...item, enabled: false } : item)));
      setGrantNotice(t('distribution.accessGrantRevoked'));
    } catch (err) {
      setGrantError(errorText(err, t));
    } finally {
      setGrantBusy(false);
    }
  };
  const save = async () => {
    setBusy(true);
    setError('');
    setSaved(false);
    try {
      const data = { name, status: state, rotate };
      if (Number(subscriptionId) !== row.subscription_id) data.subscription_id = Number(subscriptionId);
      if (permanent !== row.permanent || expires !== (row.expires_at?.slice(0, 16) || '')) {
        data.permanent = permanent;
        if (!permanent && expires) data.expires_at = `${expires}:00Z`;
      }
      const result = await distributionAPI.updateCredential(row.id, data);
      setRow(result.data);
      setName(result.data.name);
      setState(result.data.status);
      setSubscriptionId(result.data.subscription_id);
      setExpires(result.data.expires_at?.slice(0, 16) || '');
      setPermanent(result.data.permanent);
      setRotate(false);
      setCopyStatus('');
      setSaved(true);
      onSaved();
    } catch (err) {
      setError(errorText(err, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <BusinessDialog
      title={`${t('distribution.credential')} #${row.id}`}
      open
      onClose={busy ? undefined : onClose}
      actions={
        <Stack spacing={1} sx={{ width: '100%' }}>
          <Box role="status" aria-live="polite" aria-atomic="true">
            {saved && (
              <Alert severity="success" role="presentation">
                {t('distribution.saved')}
              </Alert>
            )}
          </Box>
          {error && <Alert severity="error">{error}</Alert>}
          <Stack direction="row" spacing={1} justifyContent="flex-end">
            <Button onClick={onClose} disabled={busy}>
              {t('distribution.close')}
            </Button>
            {row.status !== 'revoked' && (
              <Button variant="contained" loading={busy} onClick={save}>
                {t(busy ? 'distribution.saving' : 'distribution.save')}
              </Button>
            )}
          </Stack>
        </Stack>
      }
    >
      <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
        <StatusChip value={credentialState(row)} />
        <Chip size="small" variant="outlined" label={t(`distribution.plans.${row.plan}`, { defaultValue: row.plan || '—' })} />
      </Stack>
      {row.status === 'revoked' ? (
        <Alert severity="info">{t('distribution.deletedCredentialReadOnly')}</Alert>
      ) : (
        <Stack spacing={1}>
          <TextField
            inputRef={linkRef}
            label={t('distribution.subscriptionLink')}
            value={subscriptionURL(row.token, settings)}
            multiline
            error={copyStatus === 'error'}
            helperText={copyStatus === 'error' ? t('common.copyFailedManual') : undefined}
            slotProps={{ input: { readOnly: true } }}
          />
          <Button
            variant="outlined"
            onClick={copyLink}
            disabled={busy}
            aria-live="polite"
            aria-atomic="true"
            sx={{ alignSelf: 'flex-start' }}
          >
            {t(copyStatus === 'success' ? 'distribution.copied' : 'distribution.copyLink')}
          </Button>
        </Stack>
      )}
      <Stack spacing={2} onChange={() => setSaved(false)}>
        <TextField
          label={t('distribution.name')}
          value={name}
          disabled={readOnly}
          onChange={(e) => setName(e.target.value)}
          slotProps={{ htmlInput: { maxLength: 100 } }}
        />
        <TextField label={t('distribution.batchId')} value={row.batch || '—'} multiline slotProps={{ input: { readOnly: true } }} />
        <TextField
          select
          label={t('distribution.resourceSubscription')}
          value={subscriptionId}
          onChange={(e) => {
            setSubscriptionId(e.target.value);
            setSaved(false);
          }}
          disabled={readOnly}
          helperText={Number(subscriptionId) !== row.subscription_id ? t('distribution.resourceChangeHint') : undefined}
        >
          {!subscriptions.some((s) => s.ID === row.subscription_id) && (
            <MenuItem value={row.subscription_id}>#{row.subscription_id}</MenuItem>
          )}
          {subscriptions.map((s) => (
            <MenuItem key={s.ID} value={s.ID}>
              {s.Name}
            </MenuItem>
          ))}
        </TextField>
        <TextField
          select
          label={t('distribution.status')}
          value={state}
          onChange={(e) => {
            setState(e.target.value);
            setSaved(false);
          }}
          disabled={readOnly}
        >
          {(row.status === 'revoked' ? ['revoked'] : ['enabled', 'disabled']).map((s) => (
            <MenuItem value={s} key={s}>
              {t(`distribution.states.${s}`)}
            </MenuItem>
          ))}
        </TextField>
        <Typography color="text.secondary">
          {t('distribution.activatedAt')}: {dateText(row.activated_at)}
        </Typography>
        <FormControlLabel
          control={<Checkbox checked={permanent} onChange={(e) => setPermanent(e.target.checked)} disabled={readOnly} />}
          label={t('distribution.states.permanent')}
        />
        <TextField
          type="datetime-local"
          label={`${t('distribution.expiresAt')} (UTC)`}
          value={expires}
          onChange={(e) => setExpires(e.target.value)}
          disabled={readOnly || permanent}
          slotProps={{ inputLabel: { shrink: true } }}
          helperText={!row.activated_at ? t('distribution.activateOnRightsEditHint') : undefined}
        />
        <FormControlLabel
          control={<Checkbox checked={rotate} onChange={(e) => setRotate(e.target.checked)} disabled={readOnly} />}
          label={t('distribution.rotateToken')}
        />
        {rotate && <Alert severity="warning">{t('distribution.rotateHint')}</Alert>}
      </Stack>
      <Typography fontWeight={600}>
        {t('distribution.allowedCities')} ({row.regions?.length || 0}/{settings.region_limit ?? 2})
      </Typography>
      <Typography>{row.regions?.map((r) => `${r.province} · ${r.city}`).join(' / ') || '—'}</Typography>
      <Stack spacing={1.5}>
        <Box>
          <Typography component="h3" variant="h4">
            {t('distribution.accessGrants')}
          </Typography>
          <Typography variant="body2" color="text.secondary">
            {t('distribution.accessGrantsHint')}
          </Typography>
        </Box>
        {grantNotice && <Alert severity="success">{grantNotice}</Alert>}
        {grantError && <Alert severity="error">{grantError}</Alert>}
        {grantLoading ? (
          <Typography color="text.secondary">{t('distribution.loading')}…</Typography>
        ) : accessGrants.length === 0 ? (
          <Typography color="text.secondary">{t('distribution.accessGrantEmpty')}</Typography>
        ) : (
          <Stack spacing={1}>
            {accessGrants.map((grant) => (
              <Box
                key={grant.id}
                sx={{ p: 1.5, border: '1px solid', borderColor: 'divider', bgcolor: 'background.default', borderRadius: 1 }}
              >
                <Stack direction={{ xs: 'column', sm: 'row' }} justifyContent="space-between" spacing={1}>
                  <Box sx={{ minWidth: 0, flex: 1 }}>
                    <Typography fontWeight={600}>{grant.ip}</Typography>
                    <Typography variant="body2" color="text.secondary">
                      {t('distribution.accessGrantExpires')}: {dateText(grant.expires_at)}
                    </Typography>
                    {grant.reason && (
                      <Typography variant="body2" color="text.secondary" sx={{ overflowWrap: 'anywhere' }}>
                        {t('distribution.accessGrantReason')}: {grant.reason}
                      </Typography>
                    )}
                    {grant.last_used_at && (
                      <Typography variant="body2" color="text.secondary">
                        {t('distribution.accessGrantLastUsed')}: {dateText(grant.last_used_at)}
                      </Typography>
                    )}
                  </Box>
                  <Stack direction="row" alignItems="center" spacing={1} sx={{ flexShrink: 0 }}>
                    <Chip
                      size="small"
                      color={grant.enabled ? 'warning' : 'default'}
                      label={t(grant.enabled ? 'distribution.accessGrantActive' : 'distribution.accessGrantRevokedState')}
                    />
                    {grant.enabled && (
                      <Button
                        size="small"
                        color="error"
                        variant="outlined"
                        onClick={() => revokeAccessGrant(grant.id)}
                        disabled={grantBusy || readOnly}
                      >
                        {t('distribution.accessGrantRevoke')}
                      </Button>
                    )}
                  </Stack>
                </Stack>
              </Box>
            ))}
          </Stack>
        )}
        {row.status !== 'revoked' && (
          <Stack component="form" onSubmit={createAccessGrant} spacing={1.5}>
            <TextField
              label={t('distribution.accessGrantIp')}
              value={grantIP}
              onChange={(e) => setGrantIP(e.target.value)}
              required
              disabled={grantBusy || readOnly}
              placeholder="185.200.65.84"
            />
            <TextField
              type="datetime-local"
              label={`${t('distribution.accessGrantExpires')} (UTC)`}
              value={grantExpires}
              onChange={(e) => setGrantExpires(e.target.value)}
              required
              disabled={grantBusy || readOnly}
              slotProps={{ inputLabel: { shrink: true } }}
              helperText={t('distribution.accessGrantExpiresHint')}
            />
            <TextField
              label={t('distribution.accessGrantReason')}
              value={grantReason}
              onChange={(e) => setGrantReason(e.target.value)}
              disabled={grantBusy || readOnly}
              slotProps={{ htmlInput: { maxLength: 200 } }}
            />
            <Button type="submit" variant="outlined" disabled={grantBusy || readOnly} sx={{ alignSelf: 'flex-start' }}>
              {t('distribution.accessGrantCreate')}
            </Button>
          </Stack>
        )}
      </Stack>
      <Divider />
      <Typography component="h3" variant="h4">
        {t('distribution.recentVisits')}
      </Typography>
      {stats && stats.total_visits > 0 && (
        <Box
          sx={{
            p: 1.75,
            borderRadius: 1.5,
            border: '1px solid',
            borderColor: 'divider',
            bgcolor: 'background.default'
          }}
        >
          <Stack direction="row" alignItems="center" spacing={1} flexWrap="wrap" useFlexGap sx={{ mb: 1 }}>
            <Typography variant="subtitle2" fontWeight={600}>
              {t('distribution.credentialProfile')}
            </Typography>
            {stats.suspicious_share && (
              <Chip
                size="small"
                color="warning"
                label={t('distribution.suspiciousShare')}
                sx={{ height: 20, fontSize: '0.68rem', fontWeight: 600 }}
              />
            )}
          </Stack>
          <Box
            sx={{
              display: 'grid',
              gridTemplateColumns: { xs: 'repeat(2, 1fr)', sm: 'repeat(4, 1fr)' },
              gap: 1,
              mb: 1.5
            }}
          >
            <Box sx={{ p: 1, borderRadius: 1, bgcolor: 'action.hover' }}>
              <Typography variant="caption" color="text.secondary">
                {t('distribution.totalVisits')}
              </Typography>
              <Typography variant="h5" fontWeight={700}>
                {stats.total_visits}
              </Typography>
            </Box>
            <Box sx={{ p: 1, borderRadius: 1, bgcolor: 'action.hover' }}>
              <Typography variant="caption" color="text.secondary">
                {t('distribution.statusAllowed')}
              </Typography>
              <Typography variant="h5" fontWeight={700} color="success.main">
                {stats.allowed_visits}
              </Typography>
            </Box>
            <Box sx={{ p: 1, borderRadius: 1, bgcolor: 'action.hover' }}>
              <Typography variant="caption" color="text.secondary">
                {t('distribution.statusRegionDenied')} / 拦截
              </Typography>
              <Typography variant="h5" fontWeight={700} color={stats.denied_visits > 0 ? 'warning.main' : 'text.primary'}>
                {stats.denied_visits}
              </Typography>
            </Box>
            <Box sx={{ p: 1, borderRadius: 1, bgcolor: 'action.hover' }}>
              <Typography variant="caption" color="text.secondary">
                {t('distribution.allowedRate')}
              </Typography>
              <Typography variant="h5" fontWeight={700} color="primary.main">
                {stats.total_visits ? Math.round((stats.allowed_visits / stats.total_visits) * 100) : 0}%
              </Typography>
            </Box>
          </Box>
          {stats.regions && stats.regions.length > 0 && (
            <Box sx={{ mb: 1 }}>
              <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.5 }}>
                {t('distribution.credentialFootprint')}
              </Typography>
              <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                {stats.regions.map((reg) => (
                  <Chip
                    key={reg.name}
                    size="small"
                    variant="outlined"
                    label={`${reg.name} · ${reg.count} IP`}
                    sx={{ height: 22, fontSize: '0.72rem' }}
                  />
                ))}
              </Stack>
            </Box>
          )}
          {stats.clients && stats.clients.length > 0 && (
            <Box>
              <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.5 }}>
                {t('distribution.commonClients')}
              </Typography>
              <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                {stats.clients.map((cli) => (
                  <Chip
                    key={cli.name}
                    size="small"
                    variant="outlined"
                    color="primary"
                    label={`${cli.name} (${cli.count})`}
                    sx={{ height: 22, fontSize: '0.72rem' }}
                  />
                ))}
              </Stack>
            </Box>
          )}
          {stats.unique_hwids > 0 && (
            <Box sx={{ mt: 1 }}>
              <Stack direction="row" alignItems="center" spacing={1} sx={{ mb: 0.5 }}>
                <Typography variant="caption" color="text.secondary">
                  {t('distribution.hwidDevices')} ({stats.unique_hwids})
                </Typography>
              </Stack>
              <Stack direction="row" spacing={0.75} flexWrap="wrap" useFlexGap>
                {stats.hwids.map((hw, idx) => {
                  const short = hw.name.length > 10 ? `${hw.name.slice(0, 4)}...${hw.name.slice(-4)}` : hw.name;
                  return (
                    <Tooltip key={hw.name} title={`完整 HWID: ${hw.name} (拉取 ${hw.count} 次)`} arrow>
                      <Chip
                        size="small"
                        variant="outlined"
                        color={stats.suspicious_share ? 'warning' : 'default'}
                        label={`📱 设备 #${idx + 1} (${short}) · ${hw.count}次`}
                        sx={{ height: 22, fontSize: '0.72rem', fontFamily: 'monospace' }}
                      />
                    </Tooltip>
                  );
                })}
              </Stack>
            </Box>
          )}
        </Box>
      )}
      {visits.length === 0 ? (
        <Typography color="text.secondary">{t('distribution.empty')}</Typography>
      ) : (
        visits.map((v) => (
          <Box key={v.id} sx={{ p: 1.5, border: '1px solid', borderColor: 'divider', bgcolor: 'background.default', borderRadius: 1 }}>
            <Stack direction="row" justifyContent="space-between" alignItems="center" spacing={1}>
              <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
                <Typography fontWeight={600} variant="body2">
                  {v.location || `${v.province || ''} ${v.city || v.country || '—'}`.trim()}
                </Typography>
                {v.client && <Chip size="small" label={v.client} sx={{ height: 20, fontSize: '0.7rem', fontWeight: 500 }} />}
                {v.hwid && (
                  <Tooltip title={`硬件指纹 (HWID): ${v.hwid}`} arrow>
                    <Chip
                      size="small"
                      variant="outlined"
                      label={`📱 #${v.hwid.slice(-4)}`}
                      sx={{ height: 20, fontSize: '0.68rem', fontFamily: 'monospace' }}
                    />
                  </Tooltip>
                )}
              </Stack>
              <VisitResultChip value={v.result} />
            </Stack>
            <Typography
              variant="caption"
              color="text.secondary"
              sx={{ mt: 0.75, display: 'block', overflowWrap: 'anywhere', fontFamily: 'monospace' }}
            >
              {v.ip} · {v.ua}
            </Typography>
            <Typography variant="caption" color="text.secondary">
              {dateText(v.created_at)}
            </Typography>
          </Box>
        ))
      )}
    </BusinessDialog>
  );
}
CredentialDialog.propTypes = {
  credential: PropTypes.object.isRequired,
  settings: PropTypes.object.isRequired,
  subscriptions: PropTypes.array.isRequired,
  onClose: PropTypes.func.isRequired,
  onSaved: PropTypes.func.isRequired
};
