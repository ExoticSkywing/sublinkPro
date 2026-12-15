import PropTypes from 'prop-types';
import { useTranslation } from 'react-i18next';

// material-ui
import { useTheme, alpha } from '@mui/material/styles';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

// icons
import BoltIcon from '@mui/icons-material/Bolt';

import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { formatDateTime } from '../utils';

/**
 * 机场熔断状态徽章（悬停展示熔断原因、时间与自动恢复机制说明）
 */
export function AirportCircuitBadge({ airport, compact = false, sx }) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();

  if (!airport?.circuitBroken) return null;

  const errorMain = theme.palette.error.main;
  const textAccent = isDark ? '#fca5a5' : theme.palette.error.dark;
  const reason = airport.circuitReason?.trim() || t('airports.circuit.defaultReason');
  const brokenTime = airport.circuitBrokenAt ? formatDateTime(airport.circuitBrokenAt) : '';

  const tooltipContent = (
    <Stack spacing={0.5} sx={{ py: 0.25, maxWidth: 280 }}>
      <Typography variant="caption" sx={{ fontWeight: 700, color: 'inherit' }}>
        {t('airports.circuit.tooltipTitle')}
      </Typography>
      <Typography variant="caption" sx={{ color: 'inherit', fontWeight: 600, wordBreak: 'break-word' }}>
        {t('airports.circuit.tooltipReason', { reason })}
      </Typography>
      {brokenTime && brokenTime !== '-' && (
        <Typography variant="caption" sx={{ opacity: 0.85, color: 'inherit' }}>
          {t('airports.circuit.tooltipTime', { time: brokenTime })}
        </Typography>
      )}
      <Typography variant="caption" sx={{ opacity: 0.9, color: 'inherit', lineHeight: 1.45 }}>
        {t('airports.circuit.tooltipHint')}
      </Typography>
    </Stack>
  );

  return (
    <Tooltip title={tooltipContent} arrow enterDelay={120}>
      <Chip
        icon={<BoltIcon sx={{ fontSize: `${compact ? 12 : 13}px !important`, color: `${textAccent} !important` }} />}
        label={compact ? t('airports.circuit.badgeCompact') : t('airports.circuit.badge')}
        size="small"
        variant="filled"
        sx={[
          {
            height: 20,
            fontSize: compact ? '0.65rem' : '0.68rem',
            fontWeight: 700,
            color: textAccent,
            bgcolor: alpha(errorMain, isDark ? 0.22 : 0.12),
            border: `1px solid ${alpha(errorMain, isDark ? 0.48 : 0.34)}`,
            cursor: 'help',
            '& .MuiChip-icon': {
              ml: 0.4,
              mr: -0.3
            },
            '& .MuiChip-label': {
              px: 0.75
            }
          },
          ...(Array.isArray(sx) ? sx : sx ? [sx] : [])
        ]}
      />
    </Tooltip>
  );
}

AirportCircuitBadge.propTypes = {
  airport: PropTypes.object,
  compact: PropTypes.bool,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func])
};

/**
 * 机场卡片内紧凑熔断警示条（展示熔断原因 + 一键应急「解除熔断」）
 */
export function AirportCircuitBanner({ airport, onResetCircuit = null, resetting = false, sx }) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();

  if (!airport?.circuitBroken) return null;

  const errorMain = theme.palette.error.main;
  const textAccent = isDark ? '#fca5a5' : theme.palette.error.dark;
  const reason = airport.circuitReason?.trim() || t('airports.circuit.defaultReason');
  const brokenTime = airport.circuitBrokenAt ? formatDateTime(airport.circuitBrokenAt) : '';

  return (
    <Box
      sx={[
        {
          px: 0.95,
          py: 0.7,
          borderRadius: 1.5,
          bgcolor: alpha(errorMain, isDark ? 0.15 : 0.08),
          border: `1px solid ${alpha(errorMain, isDark ? 0.4 : 0.28)}`
        },
        ...(Array.isArray(sx) ? sx : sx ? [sx] : [])
      ]}
    >
      <Stack direction="row" alignItems="center" justifyContent="space-between" spacing={0.75}>
        <Stack direction="row" alignItems="flex-start" spacing={0.55} sx={{ minWidth: 0, flex: 1 }}>
          <BoltIcon sx={{ fontSize: 14, color: textAccent, mt: 0.15, flexShrink: 0 }} />
          <Box sx={{ minWidth: 0, flex: 1 }}>
            <Tooltip title={reason} arrow enterDelay={250}>
              <Typography
                variant="caption"
                sx={{
                  display: '-webkit-box',
                  WebkitLineClamp: 2,
                  WebkitBoxOrient: 'vertical',
                  overflow: 'hidden',
                  wordBreak: 'break-word',
                  color: textAccent,
                  fontWeight: 600,
                  fontSize: '0.7rem',
                  lineHeight: 1.35
                }}
              >
                {reason}
              </Typography>
            </Tooltip>
            {brokenTime && brokenTime !== '-' && (
              <Typography variant="caption" sx={{ display: 'block', fontSize: '0.62rem', color: 'text.secondary', mt: 0.15 }}>
                {t('airports.circuit.brokenAtShort', { time: brokenTime })}
              </Typography>
            )}
          </Box>
        </Stack>

        {onResetCircuit && (
          <Button
            size="small"
            variant="outlined"
            color="error"
            disabled={resetting}
            onClick={(event) => {
              event.stopPropagation();
              onResetCircuit(airport);
            }}
            startIcon={resetting ? <CircularProgress size={11} color="inherit" /> : null}
            sx={{
              minWidth: 0,
              minHeight: 24,
              px: 0.85,
              py: 0.15,
              borderRadius: 1.25,
              fontSize: '0.68rem',
              fontWeight: 700,
              lineHeight: 1.2,
              whiteSpace: 'nowrap',
              flexShrink: 0,
              textTransform: 'none',
              color: textAccent,
              borderColor: alpha(errorMain, isDark ? 0.5 : 0.36),
              bgcolor: alpha(errorMain, isDark ? 0.14 : 0.06),
              '&:hover': {
                borderColor: errorMain,
                bgcolor: alpha(errorMain, isDark ? 0.24 : 0.14)
              }
            }}
          >
            {resetting ? t('airports.circuit.resetting') : t('airports.circuit.resetButton')}
          </Button>
        )}
      </Stack>
    </Box>
  );
}

AirportCircuitBanner.propTypes = {
  airport: PropTypes.object,
  onResetCircuit: PropTypes.func,
  resetting: PropTypes.bool,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func])
};
