import PropTypes from 'prop-types';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';
import GpsFixedIcon from '@mui/icons-material/GpsFixed';
import CellTowerIcon from '@mui/icons-material/CellTower';
import HomeRoundedIcon from '@mui/icons-material/HomeRounded';
import DnsOutlinedIcon from '@mui/icons-material/DnsOutlined';
import { getIpAttributeChipSx } from '../utils';

const renderKindIcon = (kind, compact) => {
  const iconSx = { fontSize: `${compact ? 11.5 : 13.5}px !important`, color: 'inherit !important' };
  switch (kind) {
    case 'native':
      return <GpsFixedIcon sx={iconSx} />;
    case 'broadcast':
      return <CellTowerIcon sx={iconSx} />;
    case 'residential':
      return <HomeRoundedIcon sx={iconSx} />;
    case 'datacenter':
      return <DnsOutlinedIcon sx={iconSx} />;
    default:
      return undefined;
  }
};

/**
 * 4 类 IP 属性语义化专属图标徽章（原生IP / 广播IP / 住宅IP / 机房IP）
 * 降级状态（未检测 / 部分 / 失败）自动退回普通状态 Chip。
 */
export default function IpAttributeChip({ kind = '', label, tooltip = '', color = 'default', variant = 'outlined', compact = false, sx }) {
  const semanticSx = getIpAttributeChipSx(kind);
  const icon = renderKindIcon(kind, compact);

  const compactSx = compact
    ? {
        height: 20,
        fontSize: 10.5,
        borderRadius: 1.25,
        '& .MuiChip-icon': {
          ml: 0.55,
          mr: -0.35
        },
        '& .MuiChip-label': {
          px: 0.65,
          lineHeight: 1.2
        }
      }
    : {
        '& .MuiChip-icon': {
          ml: 0.7,
          mr: -0.35
        }
      };

  const mergedSx = [semanticSx, compactSx, ...(Array.isArray(sx) ? sx : sx ? [sx] : [])].filter(Boolean);

  const chip = <Chip icon={icon} label={label} color={semanticSx ? 'default' : color} variant={variant} size="small" sx={mergedSx} />;

  return tooltip ? (
    <Tooltip title={tooltip} arrow enterDelay={200}>
      {chip}
    </Tooltip>
  ) : (
    chip
  );
}

IpAttributeChip.propTypes = {
  kind: PropTypes.oneOf(['native', 'broadcast', 'residential', 'datacenter', '']),
  label: PropTypes.string.isRequired,
  tooltip: PropTypes.string,
  color: PropTypes.string,
  variant: PropTypes.oneOf(['outlined', 'filled']),
  compact: PropTypes.bool,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func])
};
