import { useEffect, useRef, useState } from 'react';
import { Link as RouterLink } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { useColorScheme } from '@mui/material/styles';
import { Alert, Box, Button, Chip, Container, Divider, MenuItem, Paper, Stack, Tab, Tabs, TextField, Typography } from '@mui/material';
import { withAlpha } from 'utils/colorUtils';
import { distributionPublic } from 'api/distribution';
import { dateText, credentialState, errorText, StatusChip, distributionSurfaceSx } from './components/Common';

const hexTokenPattern = /^[0-9a-f]{64}$/i;
const distributionPathPattern = /\/d\/[0-9a-f]{64}(?:$|[/?#])/i;

function parsePortalHash(hash, origin) {
  if (!hash || hash.length < 2) return '';
  const params = new URLSearchParams(hash.slice(1));
  const token = (params.get('token') || '').trim();
  if (hexTokenPattern.test(token)) {
    return `${origin}/d/${token.toLowerCase()}`;
  }
  const rawLink = (params.get('link') || '').trim();
  if (rawLink) {
    if (hexTokenPattern.test(rawLink)) {
      return `${origin}/d/${rawLink.toLowerCase()}`;
    }
    try {
      const parsed = new URL(rawLink, origin);
      if ((parsed.protocol === 'http:' || parsed.protocol === 'https:') && distributionPathPattern.test(parsed.pathname)) {
        return parsed.toString();
      }
    } catch {
      return '';
    }
  }
  return '';
}

export default function DistributionPortal() {
  const { t } = useTranslation();
  const { mode, systemMode, setMode } = useColorScheme();
  const initialHashLinkRef = useRef(null);
  if (initialHashLinkRef.current === null) {
    initialHashLinkRef.current = parsePortalHash(window.location.hash, window.location.origin);
  }
  const [tab, setTab] = useState(0);
  const [link, setLink] = useState(() => initialHashLinkRef.current || '');
  const [code, setCode] = useState('');
  const [visit, setVisit] = useState('');
  const [reason, setReason] = useState('');
  const [contact, setContact] = useState('');
  const [status, setStatus] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState(null);
  const statusID = status?.id;
  useEffect(() => {
    const resolvedLink = initialHashLinkRef.current;
    if (!resolvedLink) return;
    if (window.location.hash) {
      window.history.replaceState(null, '', window.location.pathname + window.location.search);
    }
    let active = true;
    setBusy(true);
    setError('');
    distributionPublic('status', { link: resolvedLink })
      .then((result) => {
        if (active) {
          setStatus(result);
          initialHashLinkRef.current = '';
        }
      })
      .catch((err) => {
        if (active) {
          setError(errorText(err, t));
          initialHashLinkRef.current = '';
        }
      })
      .finally(() => {
        if (active) setBusy(false);
      });
    return () => {
      active = false;
    };
  }, [t]);
  useEffect(() => {
    if (!statusID || busy) return;
    let active = true;
    let inFlight = false;
    let lastRefresh = 0;
    const refresh = async () => {
      if (document.visibilityState !== 'visible' || inFlight || Date.now() - lastRefresh < 1000) return;
      inFlight = true;
      lastRefresh = Date.now();
      try {
        const result = await distributionPublic('status', { link });
        if (active) setStatus(result);
      } catch {
        if (active) {
          setStatus(null);
          setError(t('distribution.statusLookupFailed'));
        }
      } finally {
        inFlight = false;
      }
    };
    const timer = setInterval(refresh, 60000);
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', refresh);
    return () => {
      active = false;
      clearInterval(timer);
      window.removeEventListener('focus', refresh);
      document.removeEventListener('visibilitychange', refresh);
    };
  }, [statusID, link, busy, t]);
  const lookup = async () => {
    setStatus(null);
    const result = await distributionPublic('status', { link });
    setStatus(result);
    return result;
  };
  const perform = async (action) => {
    setBusy(true);
    setError('');
    setMessage(null);
    try {
      await action();
    } catch (err) {
      setError(errorText(err, t));
    } finally {
      setBusy(false);
    }
  };
  const submit = (event) => {
    event.preventDefault();
    perform(async () => {
      if (tab === 0) {
        const result = await distributionPublic('redeem', { link, code });
        setCode('');
        const isGacha =
          result.kind === 'free' &&
          !result.already_redeemed &&
          (result.gacha_tier > 0 || (Array.isArray(result.gacha_shots) && result.gacha_shots.length > 0));
        setMessage({
          severity: result.already_redeemed ? 'info' : 'success',
          key: result.already_redeemed
            ? result.kind === 'free'
              ? 'distribution.freeAlreadyRedeemed'
              : 'distribution.cardAlreadyRedeemed'
            : 'distribution.redeemSuccess',
          time: dateText(result.created_at),
          gacha: isGacha
            ? {
                tier: result.gacha_tier || 0,
                shots: Array.isArray(result.gacha_shots) ? result.gacha_shots : [],
                grantedDays: result.granted_days ?? 0,
                capped: Boolean(result.capped)
              }
            : null
        });
      } else {
        await distributionPublic('region-requests', { link, visit_id: Number(visit), reason, contact });
        setReason('');
        setMessage({ severity: 'success', key: 'distribution.applySuccess' });
      }
      try {
        await lookup();
      } catch {
        // The mutation has completed. Do not present a status-fetch failure as
        // a failed redemption, or leave a stale expiry displayed underneath.
        setError(t('distribution.statusRefreshFailed'));
      }
    });
  };
  return (
    <Box
      component="main"
      sx={{ ...distributionSurfaceSx, minHeight: '100dvh', bgcolor: 'background.default', py: { xs: 3, sm: 6 }, px: 2 }}
    >
      <Container maxWidth="sm" disableGutters>
        <Stack direction="row" justifyContent="space-between" alignItems="center" sx={{ mb: 3 }}>
          <Typography component="span" variant="h4">
            {t('distribution.portalBrand')}
          </Typography>
          <Button size="small" onClick={() => setMode((mode === 'system' ? systemMode : mode) === 'dark' ? 'light' : 'dark')}>
            {t('distribution.toggleTheme')}
          </Button>
        </Stack>
        <Paper variant="outlined" sx={{ p: { xs: 2, sm: 4 }, borderRadius: 2 }}>
          <Stack spacing={3}>
            <Box>
              <Typography component="h1" variant="h2" sx={{ fontSize: 24, mb: 1 }}>
                {t('distribution.portalTitle')}
              </Typography>
              <Typography color="text.secondary">{t('distribution.portalDescription')}</Typography>
            </Box>
            <Tabs
              value={tab}
              onChange={(_, value) => {
                setTab(value);
                setError('');
                setMessage(null);
              }}
              variant="fullWidth"
              aria-label={t('distribution.portalActions')}
            >
              <Tab disabled={busy} id="portal-tab-0" aria-controls="portal-panel" label={t('distribution.redeem')} />
              <Tab disabled={busy} id="portal-tab-1" aria-controls="portal-panel" label={t('distribution.regionApplication')} />
            </Tabs>
            <Box component="form" onSubmit={submit} id="portal-panel" role="tabpanel" aria-labelledby={`portal-tab-${tab}`}>
              <Stack spacing={2}>
                <TextField
                  label={t('distribution.subscriptionLink')}
                  value={link}
                  disabled={busy}
                  onChange={(e) => {
                    setLink(e.target.value);
                    setStatus(null);
                    setVisit('');
                    setMessage(null);
                    setError('');
                  }}
                  required
                  fullWidth
                  autoComplete="off"
                  slotProps={{ htmlInput: { maxLength: 2048, spellCheck: false } }}
                  helperText={t('distribution.linkHint')}
                />
                <Button type="button" variant="outlined" disabled={busy || !link.trim()} onClick={() => perform(lookup)}>
                  {t('distribution.queryStatus')}
                </Button>
                {tab === 0 ? (
                  <TextField
                    label={t('distribution.cardCode')}
                    value={code}
                    onChange={(e) => {
                      setCode(e.target.value);
                      setMessage(null);
                      setError('');
                    }}
                    disabled={busy}
                    required
                    fullWidth
                    autoComplete="off"
                    slotProps={{ htmlInput: { maxLength: 128, spellCheck: false } }}
                  />
                ) : (
                  <>
                    <Alert severity="info">{t('distribution.regionHint')}</Alert>
                    <TextField
                      select
                      label={t('distribution.targetCity')}
                      value={visit}
                      onChange={(e) => setVisit(e.target.value)}
                      required
                      fullWidth
                      disabled={!status?.candidates?.length}
                      helperText={!status?.candidates?.length ? t('distribution.noCandidate') : t('distribution.candidateHint')}
                    >
                      {(status?.candidates || []).map((item) => (
                        <MenuItem key={item.id} value={item.id}>
                          {item.province} · {item.city}
                        </MenuItem>
                      ))}
                    </TextField>
                    <TextField
                      label={t('distribution.reason')}
                      value={reason}
                      onChange={(e) => setReason(e.target.value)}
                      required
                      multiline
                      minRows={3}
                      slotProps={{ htmlInput: { minLength: 3, maxLength: 1000 } }}
                    />
                    <TextField
                      label={t('distribution.contactOptional')}
                      value={contact}
                      onChange={(e) => setContact(e.target.value)}
                      slotProps={{ htmlInput: { maxLength: 200 } }}
                    />
                  </>
                )}
                {error && <Alert severity="error">{error}</Alert>}
                <Box role="status" aria-live="polite" aria-atomic="true">
                  {message &&
                    (message.gacha ? (
                      <Box
                        sx={(theme) => {
                          const palette = theme.vars?.palette || theme.palette;
                          const accent =
                            message.gacha.tier >= 5
                              ? palette.warning.main
                              : message.gacha.grantedDays === 0
                                ? palette.info.main
                                : palette.success.main;
                          return {
                            p: 2,
                            borderRadius: 2,
                            border: '1px solid',
                            borderColor: withAlpha(accent, 0.45),
                            bgcolor: withAlpha(accent, 0.1)
                          };
                        }}
                      >
                        <Stack spacing={1.25}>
                          <Stack direction="row" justifyContent="space-between" alignItems="center" spacing={1} flexWrap="wrap" useFlexGap>
                            <Typography variant="subtitle1" fontWeight={700}>
                              {t('distribution.gachaResultTitle')}
                            </Typography>
                            {message.gacha.tier > 0 && (
                              <Chip
                                size="small"
                                color={message.gacha.tier >= 4 ? 'warning' : 'primary'}
                                label={t('distribution.gachaTierBadge', {
                                  tier: message.gacha.tier,
                                  stars: '★'.repeat(Math.min(message.gacha.tier, 5))
                                })}
                                sx={{ fontWeight: 700 }}
                              />
                            )}
                          </Stack>
                          <Typography variant="h4" fontWeight={700}>
                            {t('distribution.gachaTotalDays', { days: message.gacha.grantedDays })}
                          </Typography>
                          {message.gacha.shots.length === 3 && (
                            <Typography variant="body2" color="text.secondary">
                              {t('distribution.gachaShotsDetail', {
                                s1: message.gacha.shots[0],
                                s2: message.gacha.shots[1],
                                s3: message.gacha.shots[2]
                              })}
                            </Typography>
                          )}
                          {message.gacha.grantedDays === 0 && (
                            <Alert severity="info" role="presentation">
                              {t('distribution.gachaZeroHint')}
                            </Alert>
                          )}
                          {message.gacha.capped && (
                            <Alert severity="warning" role="presentation">
                              {t('distribution.gachaCappedHint', { days: status?.free_max_cap_days || 10 })}
                            </Alert>
                          )}
                          {message.gacha.grantedDays > 0 && (
                            <Typography variant="body2" color="text.secondary">
                              {t('distribution.redeemSuccess')}
                            </Typography>
                          )}
                        </Stack>
                      </Box>
                    ) : (
                      <Alert severity={message.severity} role="presentation">
                        {t(message.key, { time: message.time })}
                      </Alert>
                    ))}
                </Box>
                <Button type="submit" size="large" variant="contained" disabled={busy || (tab === 1 && !visit)}>
                  {busy ? t('distribution.processing') : t(tab === 0 ? 'distribution.redeem' : 'distribution.submitApplication')}
                </Button>
              </Stack>
            </Box>
            {status && (
              <Box sx={{ bgcolor: 'background.default', border: '1px solid', borderColor: 'divider', p: 2, borderRadius: 1 }}>
                <Stack spacing={2}>
                  <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={1} flexWrap="wrap" useFlexGap>
                    <Typography fontWeight={600}>{t('distribution.yourSubscription')}</Typography>
                    <StatusChip value={credentialState(status)} />
                  </Stack>
                  <Typography>
                    {t('distribution.plan')}: {t(`distribution.plans.${status.plan}`, { defaultValue: status.plan || '—' })}
                  </Typography>
                  <Typography>
                    {t('distribution.expiresAt')}: {status.permanent ? t('distribution.states.permanent') : dateText(status.expires_at)}
                  </Typography>
                  {status.plan === 'free' && status.free_max_cap_days > 0 && status.free_renew_window_days > 0 && (
                    <Typography variant="body2" color="text.secondary">
                      {t('distribution.portalFreeRuleHint', {
                        window: status.free_renew_window_days,
                        cap: status.free_max_cap_days
                      })}
                    </Typography>
                  )}
                  <Typography color="text.secondary">
                    {t('distribution.allowedCities')} ({status.regions.length}/{status.region_limit ?? '—'}):{' '}
                    {status.regions.map((r) => `${r.province}·${r.city}`).join(' / ') || t('distribution.notActivatedHint')}
                  </Typography>
                  {status.requests.length > 0 && (
                    <>
                      <Divider />
                      <Typography fontWeight={600}>{t('distribution.applicationHistory')}</Typography>
                      {status.requests.map((r) => (
                        <Box key={r.id}>
                          <Stack direction="row" spacing={1} alignItems="center">
                            <Typography>
                              {r.province} · {r.city}
                            </Typography>
                            <StatusChip value={r.status} />
                          </Stack>
                          <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
                            {r.reply || dateText(r.created_at)}
                          </Typography>
                        </Box>
                      ))}
                    </>
                  )}
                </Stack>
              </Box>
            )}
          </Stack>
        </Paper>
        <Stack direction="row" justifyContent="center" sx={{ mt: 3 }}>
          <Button component={RouterLink} to="/admin/login" size="small">
            {t('distribution.adminEntry')}
          </Button>
        </Stack>
      </Container>
    </Box>
  );
}
