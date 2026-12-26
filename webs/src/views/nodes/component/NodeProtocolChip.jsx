import { memo } from 'react';
import PropTypes from 'prop-types';

// material-ui
import { alpha, useTheme } from '@mui/material/styles';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';
import useResolvedColorScheme from 'hooks/useResolvedColorScheme';
import { useTranslation } from 'react-i18next';

// utils
import { resolveProtocolPresentationFromLink } from 'utils/protocolPresentation';
import { getNodeThemeTokens } from '../nodeTheme';

const NodeProtocolChipView = memo(function NodeProtocolChipView({ link, protocolMeta, maxWidth, fallbackColor, isDark, t }) {
  const protocol = resolveProtocolPresentationFromLink(link, protocolMeta);
  const chipColor = protocol.color || fallbackColor;

  return (
    <Tooltip title={t('nodes.protocol.tooltip', { protocol: protocol.label })}>
      <Chip
        label={protocol.label}
        size="small"
        sx={{
          maxWidth,
          color: chipColor,
          bgcolor: alpha(chipColor, isDark ? 0.14 : 0.08),
          border: '1px solid',
          borderColor: alpha(chipColor, isDark ? 0.42 : 0.28),
          '& .MuiChip-label': {
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            fontWeight: 700,
            letterSpacing: 0.2
          }
        }}
      />
    </Tooltip>
  );
});

NodeProtocolChipView.propTypes = {
  link: PropTypes.string,
  protocolMeta: PropTypes.array,
  maxWidth: PropTypes.oneOfType([PropTypes.number, PropTypes.string]),
  fallbackColor: PropTypes.string.isRequired,
  isDark: PropTypes.bool.isRequired,
  t: PropTypes.func.isRequired
};

function NodeProtocolChipStandalone({ link, protocolMeta, maxWidth = 92 }) {
  const theme = useTheme();
  const { t } = useTranslation();
  const { isDark } = useResolvedColorScheme();
  const tokens = getNodeThemeTokens(theme, isDark);

  return (
    <NodeProtocolChipView
      link={link}
      protocolMeta={protocolMeta}
      maxWidth={maxWidth}
      fallbackColor={tokens.palette.primary.main}
      isDark={isDark}
      t={t}
    />
  );
}

NodeProtocolChipStandalone.propTypes = {
  link: PropTypes.string,
  protocolMeta: PropTypes.array,
  maxWidth: PropTypes.oneOfType([PropTypes.number, PropTypes.string])
};

const NodeProtocolChip = memo(function NodeProtocolChip({ link, protocolMeta, maxWidth = 92, themeTokens, isDark, t }) {
  if (themeTokens && isDark !== undefined && t) {
    return (
      <NodeProtocolChipView
        link={link}
        protocolMeta={protocolMeta}
        maxWidth={maxWidth}
        fallbackColor={themeTokens.palette.primary.main}
        isDark={isDark}
        t={t}
      />
    );
  }

  return <NodeProtocolChipStandalone link={link} protocolMeta={protocolMeta} maxWidth={maxWidth} />;
});

NodeProtocolChip.propTypes = {
  link: PropTypes.string,
  protocolMeta: PropTypes.array,
  maxWidth: PropTypes.oneOfType([PropTypes.number, PropTypes.string]),
  themeTokens: PropTypes.object,
  isDark: PropTypes.bool,
  t: PropTypes.func
};

export default NodeProtocolChip;
