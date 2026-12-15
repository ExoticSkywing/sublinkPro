import { useEffect, useState } from 'react';
import PropTypes from 'prop-types';

import { useTheme } from '@mui/material/styles';
import Alert from '@mui/material/Alert';
import Autocomplete from '@mui/material/Autocomplete';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Checkbox from '@mui/material/Checkbox';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Collapse from '@mui/material/Collapse';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import FormControlLabel from '@mui/material/FormControlLabel';
import Stack from '@mui/material/Stack';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import { useTranslation } from 'react-i18next';

import NetworkCheckIcon from '@mui/icons-material/NetworkCheck';
import { testAirportProxy } from 'api/airports';
import CronExpressionGenerator from 'components/CronExpressionGenerator';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { getReadableTextTokens, getSurfaceTokens } from 'themes/surfaceTokens';
import { withAlpha } from 'utils/colorUtils';
import {
  CN_DOMESTIC_PROXY_LINK,
  PROXY_DOWNLOAD_PRESETS,
  QUICK_USER_AGENT_OPTIONS,
  USER_AGENT_OPTIONS,
  filterUserAgentOptions
} from '../utils';
import AirportDialogSection from './AirportDialogSection';

export default function AirportBatchEditDialog({
  open,
  selectedCount,
  batchForm,
  setBatchForm,
  groupOptions,
  onClose,
  onSubmit,
  submitting
}) {
  const theme = useTheme();
  const { isDark } = useResolvedColorScheme();
  const { palette, dialogSurface, dialogSurfaceGradient, mutedPanelSurface, nestedPanelSurface, panelBorder } = getSurfaceTokens(
    theme,
    isDark
  );
  const { primaryText, secondaryText } = getReadableTextTokens(theme, isDark);
  const { t } = useTranslation();

  const [testingProxy, setTestingProxy] = useState(false);
  const [proxyTestState, setProxyTestState] = useState(null);

  useEffect(() => {
    setProxyTestState(null);
  }, [open, batchForm.proxyLink, batchForm.downloadWithProxy, batchForm.applyProxy]);

  const handleTestProxyEgress = async () => {
    setTestingProxy(true);
    setProxyTestState(null);
    try {
      const response = await testAirportProxy({ proxyLink: (batchForm.proxyLink || '').trim() });
      const data = response?.data || {};
      const detailParts = [data.location, data.isp].filter(Boolean);
      setProxyTestState({
        ok: true,
        isDomestic: Boolean(data.isDomestic),
        ip: data.ip || '-',
        detail: detailParts.join(' · ') || data.country || '-',
        latency: data.latencyMs ?? 0
      });
    } catch (error) {
      setProxyTestState({
        ok: false,
        message: error?.response?.data?.msg || error?.message || 'Error'
      });
    } finally {
      setTestingProxy(false);
    }
  };

  const summaryItems = [];

  if (batchForm.applyGroup) {
    summaryItems.push({
      label: t('airports.batchEdit.summary.group'),
      value: batchForm.group.trim() ? batchForm.group.trim() : t('airports.batchEdit.summary.clearGroup')
    });
  }
  if (batchForm.applySchedule) {
    summaryItems.push({
      label: t('airports.batchEdit.summary.schedule'),
      value: batchForm.cronExpr.trim() || t('airports.batchEdit.summary.unset')
    });
  }
  if (batchForm.applyUserAgent) {
    summaryItems.push({
      label: t('airports.batchEdit.summary.userAgent'),
      value: (batchForm.userAgent || '').trim() || t('airports.batchEdit.summary.defaultUserAgent')
    });
  }
  if (batchForm.applyProxy) {
    const rawProxy = (batchForm.proxyLink || '').trim();
    const proxyDesc = !batchForm.downloadWithProxy
      ? t('airports.batchEdit.summary.proxyDisabled')
      : rawProxy === CN_DOMESTIC_PROXY_LINK
        ? t('airports.batchEdit.summary.proxyCnHome')
        : rawProxy || t('airports.batchEdit.summary.proxyAutoBest');
    summaryItems.push({
      label: t('airports.batchEdit.summary.proxy'),
      value: proxyDesc
    });
  }

  const controlRowSx = {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 2,
    px: 1.5,
    py: 1.25,
    borderRadius: 2,
    bgcolor: isDark ? withAlpha(palette.background.paper, 0.2) : withAlpha(palette.background.paper, 0.92),
    border: '1px solid',
    borderColor: panelBorder
  };

  return (
    <Dialog
      open={open}
      onClose={submitting ? undefined : onClose}
      maxWidth="md"
      fullWidth
      PaperProps={{
        sx: {
          borderRadius: 2.5,
          border: '1px solid',
          borderColor: panelBorder,
          bgcolor: dialogSurface,
          backgroundImage: dialogSurfaceGradient
        }
      }}
    >
      <DialogTitle
        sx={{
          pb: 1.5,
          color: primaryText,
          bgcolor: mutedPanelSurface,
          borderBottom: '1px solid',
          borderColor: panelBorder
        }}
      >
        {t('airports.batchEdit.title')}
      </DialogTitle>
      <DialogContent dividers sx={{ pt: 2.5, pb: 2, bgcolor: 'transparent', borderColor: panelBorder }}>
        <Stack spacing={2.5}>
          <Alert severity={summaryItems.length > 0 ? 'info' : 'warning'}>
            {summaryItems.length > 0
              ? t('airports.batchEdit.messages.selectedWithSummary', {
                  count: selectedCount,
                  summary: summaryItems.map((item) => `${item.label}${item.value}`).join(t('airports.batchEdit.summarySeparator'))
                })
              : t('airports.batchEdit.messages.selectedOnly', { count: selectedCount })}
          </Alert>

          <AirportDialogSection
            title={t('airports.batchEdit.sections.group.title')}
            surface={nestedPanelSurface}
            borderColor={panelBorder}
            titleColor={primaryText}
          >
            <FormControlLabel
              control={
                <Checkbox checked={batchForm.applyGroup} onChange={(e) => setBatchForm({ ...batchForm, applyGroup: e.target.checked })} />
              }
              label={t('airports.batchEdit.sections.group.switch')}
              sx={{ color: primaryText, alignItems: 'flex-start', m: 0 }}
            />
            <Collapse in={batchForm.applyGroup}>
              <Stack spacing={1.5} sx={{ mt: 1.5 }}>
                <Autocomplete
                  freeSolo
                  size="small"
                  options={groupOptions}
                  value={batchForm.group}
                  onChange={(e, newValue) => setBatchForm({ ...batchForm, group: newValue || '' })}
                  onInputChange={(e, newValue) => setBatchForm({ ...batchForm, group: newValue ?? '' })}
                  renderInput={(params) => (
                    <TextField
                      {...params}
                      label={t('airports.batchEdit.sections.group.fieldLabel')}
                      placeholder={t('airports.batchEdit.sections.group.placeholder')}
                    />
                  )}
                />
                <Typography variant="caption" sx={{ color: secondaryText }}>
                  {t('airports.batchEdit.sections.group.helper')}
                </Typography>
              </Stack>
            </Collapse>
          </AirportDialogSection>

          <AirportDialogSection
            title={t('airports.batchEdit.sections.schedule.title')}
            surface={nestedPanelSurface}
            borderColor={panelBorder}
            titleColor={primaryText}
          >
            <Stack spacing={2}>
              <Box>
                <Box sx={controlRowSx}>
                  <Box sx={{ pr: 2 }}>
                    <Typography variant="body2" sx={{ color: primaryText }}>
                      {t('airports.batchEdit.sections.schedule.fieldLabel')}
                    </Typography>
                    <Typography variant="caption" sx={{ color: secondaryText }}>
                      {t('airports.batchEdit.sections.schedule.description')}
                    </Typography>
                  </Box>
                  <Switch
                    checked={batchForm.applySchedule}
                    onChange={(e) => setBatchForm({ ...batchForm, applySchedule: e.target.checked })}
                  />
                </Box>
                <Collapse in={batchForm.applySchedule}>
                  <Box sx={{ mt: 1.5 }}>
                    <CronExpressionGenerator
                      value={batchForm.cronExpr}
                      onChange={(value) => setBatchForm({ ...batchForm, cronExpr: value })}
                      label=""
                      helperText={t('airports.batchEdit.sections.schedule.helper')}
                    />
                  </Box>
                </Collapse>
              </Box>
            </Stack>
          </AirportDialogSection>

          <AirportDialogSection
            title={t('airports.batchEdit.sections.userAgent.title')}
            surface={nestedPanelSurface}
            borderColor={panelBorder}
            titleColor={primaryText}
          >
            <FormControlLabel
              control={
                <Checkbox
                  checked={Boolean(batchForm.applyUserAgent)}
                  onChange={(e) => setBatchForm({ ...batchForm, applyUserAgent: e.target.checked })}
                />
              }
              label={t('airports.batchEdit.sections.userAgent.switch')}
              sx={{ color: primaryText, alignItems: 'flex-start', m: 0 }}
            />
            <Collapse in={Boolean(batchForm.applyUserAgent)}>
              <Stack spacing={1.25} sx={{ mt: 1.5 }}>
                <Autocomplete
                  freeSolo
                  size="small"
                  options={USER_AGENT_OPTIONS}
                  filterOptions={(options, state) => filterUserAgentOptions(options, state.inputValue, batchForm.userAgent || '', t)}
                  getOptionLabel={(option) => (typeof option === 'string' ? option : option.value)}
                  value={batchForm.userAgent || ''}
                  onChange={(_, newValue) => {
                    const value = typeof newValue === 'string' ? newValue : (newValue?.value ?? '');
                    setBatchForm({ ...batchForm, userAgent: value });
                  }}
                  onInputChange={(_, newValue, reason) => {
                    if (reason === 'input' || reason === 'clear') {
                      setBatchForm({ ...batchForm, userAgent: newValue ?? '' });
                    }
                  }}
                  renderOption={(props, option) => (
                    <Box component="li" {...props} key={option.id || option.value || 'empty'} sx={{ py: 0.75 }}>
                      <Box sx={{ width: '100%', minWidth: 0 }}>
                        <Stack direction="row" spacing={0.75} alignItems="center">
                          <Typography variant="body2" sx={{ color: primaryText, fontWeight: 600 }}>
                            {option.labelKey ? t(option.labelKey) : option.label}
                          </Typography>
                          {option.recommended && (
                            <Chip
                              label={t('airports.form.userAgentOptions.recommendedBadge')}
                              size="small"
                              color="success"
                              variant="outlined"
                              sx={{ height: 18, fontSize: '0.65rem', fontWeight: 700 }}
                            />
                          )}
                        </Stack>
                        {option.value && (
                          <Typography
                            variant="caption"
                            sx={{
                              display: 'block',
                              color: isDark ? palette.primary.light : palette.primary.main,
                              fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
                              fontSize: '0.7rem',
                              wordBreak: 'break-all'
                            }}
                          >
                            {option.value}
                          </Typography>
                        )}
                      </Box>
                    </Box>
                  )}
                  renderInput={(params) => (
                    <TextField
                      {...params}
                      label={t('airports.batchEdit.sections.userAgent.fieldLabel')}
                      placeholder={t('airports.batchEdit.sections.userAgent.placeholder')}
                    />
                  )}
                />

                <Stack direction="row" spacing={0.6} useFlexGap sx={{ flexWrap: 'wrap', alignItems: 'center' }}>
                  <Typography variant="caption" sx={{ color: secondaryText, mr: 0.25 }}>
                    {t('airports.form.userAgentOptions.quickPickLabel')}
                  </Typography>
                  {QUICK_USER_AGENT_OPTIONS.map((preset) => {
                    const selected = (batchForm.userAgent || '').trim() === preset.value;
                    return (
                      <Chip
                        key={preset.id}
                        size="small"
                        clickable
                        label={t(preset.quickKey)}
                        color={selected ? 'primary' : 'default'}
                        variant={selected ? 'filled' : 'outlined'}
                        onClick={() => setBatchForm({ ...batchForm, userAgent: preset.value })}
                        sx={{ height: 22, fontSize: '0.7rem', fontWeight: selected ? 700 : 500 }}
                      />
                    );
                  })}
                </Stack>

                <Typography variant="caption" sx={{ color: secondaryText }}>
                  {t('airports.batchEdit.sections.userAgent.helper')}
                </Typography>
              </Stack>
            </Collapse>
          </AirportDialogSection>

          <AirportDialogSection
            title={t('airports.batchEdit.sections.proxy.title')}
            surface={nestedPanelSurface}
            borderColor={panelBorder}
            titleColor={primaryText}
          >
            <FormControlLabel
              control={
                <Checkbox
                  checked={Boolean(batchForm.applyProxy)}
                  onChange={(e) => setBatchForm({ ...batchForm, applyProxy: e.target.checked })}
                />
              }
              label={t('airports.batchEdit.sections.proxy.switch')}
              sx={{ color: primaryText, alignItems: 'flex-start', m: 0 }}
            />
            <Collapse in={Boolean(batchForm.applyProxy)}>
              <Stack spacing={1.25} sx={{ mt: 1.5 }}>
                <Box sx={controlRowSx}>
                  <Box sx={{ pr: 2 }}>
                    <Typography variant="body2" sx={{ color: primaryText }}>
                      {t('airports.batchEdit.sections.proxy.enableLabel')}
                    </Typography>
                    <Typography variant="caption" sx={{ color: secondaryText }}>
                      {t('airports.batchEdit.sections.proxy.enableDescription')}
                    </Typography>
                  </Box>
                  <Switch
                    checked={Boolean(batchForm.downloadWithProxy)}
                    onChange={(e) => setBatchForm({ ...batchForm, downloadWithProxy: e.target.checked })}
                  />
                </Box>

                <Collapse in={Boolean(batchForm.downloadWithProxy)}>
                  <Stack spacing={1}>
                    <TextField
                      fullWidth
                      size="small"
                      label={t('airports.batchEdit.sections.proxy.fieldLabel')}
                      placeholder={t('airports.batchEdit.sections.proxy.placeholder')}
                      value={batchForm.proxyLink || ''}
                      onChange={(e) => setBatchForm({ ...batchForm, proxyLink: e.target.value })}
                    />

                    <Stack
                      direction="row"
                      spacing={0.75}
                      useFlexGap
                      justifyContent="space-between"
                      alignItems="center"
                      sx={{ flexWrap: 'wrap' }}
                    >
                      <Stack direction="row" spacing={0.6} useFlexGap sx={{ flexWrap: 'wrap', alignItems: 'center' }}>
                        <Typography variant="caption" sx={{ color: secondaryText, mr: 0.25 }}>
                          {t('airports.form.proxyDownload.quickPickLabel')}
                        </Typography>
                        {PROXY_DOWNLOAD_PRESETS.map((preset) => {
                          const selected = (batchForm.proxyLink || '').trim() === preset.value;
                          return (
                            <Chip
                              key={preset.id}
                              size="small"
                              clickable
                              label={t(preset.labelKey)}
                              color={selected ? (preset.domestic ? 'success' : 'primary') : 'default'}
                              variant={selected ? 'filled' : 'outlined'}
                              onClick={() => setBatchForm({ ...batchForm, proxyLink: preset.value })}
                              sx={{ height: 23, fontSize: '0.71rem', fontWeight: selected ? 700 : 500 }}
                            />
                          );
                        })}
                      </Stack>

                      <Button
                        size="small"
                        variant="outlined"
                        disabled={testingProxy}
                        onClick={handleTestProxyEgress}
                        startIcon={testingProxy ? <CircularProgress size={12} color="inherit" /> : <NetworkCheckIcon sx={{ fontSize: 15 }} />}
                        sx={{
                          minHeight: 24,
                          px: 1,
                          py: 0.2,
                          borderRadius: 1.5,
                          fontSize: '0.72rem',
                          fontWeight: 600,
                          textTransform: 'none'
                        }}
                      >
                        {testingProxy ? t('airports.form.proxyDownload.testingButton') : t('airports.form.proxyDownload.testButton')}
                      </Button>
                    </Stack>

                    {proxyTestState && (
                      <Alert
                        severity={!proxyTestState.ok ? 'error' : proxyTestState.isDomestic ? 'success' : 'info'}
                        sx={{ py: 0.25, px: 1.25 }}
                      >
                        <Typography variant="caption" sx={{ fontWeight: 600 }}>
                          {!proxyTestState.ok
                            ? t('airports.form.proxyDownload.testFailed', { message: proxyTestState.message })
                            : proxyTestState.isDomestic
                              ? t('airports.form.proxyDownload.testDomesticOk', {
                                  ip: proxyTestState.ip,
                                  detail: proxyTestState.detail,
                                  latency: proxyTestState.latency
                                })
                              : t('airports.form.proxyDownload.testOverseasOk', {
                                  ip: proxyTestState.ip,
                                  detail: proxyTestState.detail,
                                  latency: proxyTestState.latency
                                })}
                        </Typography>
                      </Alert>
                    )}
                  </Stack>
                </Collapse>

                <Typography variant="caption" sx={{ color: secondaryText }}>
                  {t('airports.batchEdit.sections.proxy.helper')}
                </Typography>
              </Stack>
            </Collapse>
          </AirportDialogSection>
        </Stack>
      </DialogContent>
      <DialogActions
        sx={{
          px: 3,
          py: 2,
          bgcolor: mutedPanelSurface,
          borderTop: '1px solid',
          borderColor: panelBorder
        }}
      >
        <Button onClick={onClose} disabled={submitting}>
          {t('common.cancel')}
        </Button>
        <Button variant="contained" onClick={onSubmit} disabled={submitting}>
          {submitting ? t('common.saving') : t('airports.batchEdit.actions.confirm')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}

AirportBatchEditDialog.propTypes = {
  open: PropTypes.bool.isRequired,
  selectedCount: PropTypes.number.isRequired,
  batchForm: PropTypes.shape({
    applyGroup: PropTypes.bool.isRequired,
    group: PropTypes.string.isRequired,
    applySchedule: PropTypes.bool.isRequired,
    cronExpr: PropTypes.string.isRequired,
    applyUserAgent: PropTypes.bool,
    userAgent: PropTypes.string,
    applyProxy: PropTypes.bool,
    downloadWithProxy: PropTypes.bool,
    proxyLink: PropTypes.string
  }).isRequired,
  setBatchForm: PropTypes.func.isRequired,
  groupOptions: PropTypes.array.isRequired,
  onClose: PropTypes.func.isRequired,
  onSubmit: PropTypes.func.isRequired,
  submitting: PropTypes.bool
};

AirportBatchEditDialog.defaultProps = {
  submitting: false
};
