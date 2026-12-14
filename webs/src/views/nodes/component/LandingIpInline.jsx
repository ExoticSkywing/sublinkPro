import PropTypes from 'prop-types';
import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { alpha } from '@mui/material/styles';
import IconButton from '@mui/material/IconButton';
import Stack from '@mui/material/Stack';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import CheckIcon from '@mui/icons-material/Check';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';

/**
 * 紧凑落地 IP 行内展示组件：等宽可点击查看 IP 详情 + 一键复制微按钮
 * 外层自带 data-stop-row-click="true"，在外层表格行/移动卡片中使用不会误触打开详情弹窗。
 */
export default function LandingIpInline({ ip = '', onIPClick, onCopy, fontSize = 11, placeholder = '-', sx }) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const timerRef = useRef(null);

  useEffect(() => {
    setCopied(false);
  }, [ip]);

  useEffect(
    () => () => {
      if (timerRef.current) {
        clearTimeout(timerRef.current);
      }
    },
    []
  );

  if (!ip) {
    return (
      <Typography
        variant="caption"
        color="text.disabled"
        sx={[{ display: 'block', fontSize, lineHeight: 1.25 }, ...(Array.isArray(sx) ? sx : sx ? [sx] : [])]}
      >
        {placeholder}
      </Typography>
    );
  }

  const handleCopy = (e) => {
    e.stopPropagation();
    if (onCopy) {
      onCopy(ip);
    } else if (navigator.clipboard?.writeText) {
      navigator.clipboard.writeText(ip).catch(() => {});
    }
    setCopied(true);
    if (timerRef.current) {
      clearTimeout(timerRef.current);
    }
    timerRef.current = setTimeout(() => {
      setCopied(false);
      timerRef.current = null;
    }, 1500);
  };

  return (
    <Stack
      direction="row"
      alignItems="center"
      spacing={0.35}
      data-stop-row-click="true"
      sx={[{ minWidth: 0, maxWidth: '100%' }, ...(Array.isArray(sx) ? sx : sx ? [sx] : [])]}
    >
      <Tooltip title={onIPClick ? `${ip} · ${t('nodes.details.viewIpDetails')}` : ip} arrow enterDelay={200}>
        <Typography
          variant="caption"
          noWrap
          onClick={
            onIPClick
              ? (e) => {
                  e.stopPropagation();
                  onIPClick(ip);
                }
              : undefined
          }
          sx={{
            fontSize,
            fontFamily: 'monospace',
            fontWeight: 600,
            color: onIPClick ? 'primary.main' : 'text.primary',
            cursor: onIPClick ? 'pointer' : 'default',
            lineHeight: 1.3,
            minWidth: 0,
            flexShrink: 1,
            '&:hover': onIPClick ? { textDecoration: 'underline' } : {}
          }}
        >
          {ip}
        </Typography>
      </Tooltip>
      <Tooltip title={copied ? t('common.copied') : t('nodes.details.copyIp')} arrow enterDelay={150}>
        <IconButton
          size="small"
          aria-label={t('nodes.details.copyIp')}
          onClick={handleCopy}
          sx={{
            width: 20,
            height: 20,
            p: 0.25,
            borderRadius: 1,
            flexShrink: 0,
            color: copied ? 'success.main' : 'text.secondary',
            '&:hover': {
              color: copied ? 'success.main' : 'primary.main',
              bgcolor: (theme) => alpha(theme.palette.primary.main, 0.1)
            }
          }}
        >
          {copied ? <CheckIcon sx={{ fontSize: 12.5 }} /> : <ContentCopyIcon sx={{ fontSize: 11.5 }} />}
        </IconButton>
      </Tooltip>
    </Stack>
  );
}

LandingIpInline.propTypes = {
  ip: PropTypes.string,
  onIPClick: PropTypes.func,
  onCopy: PropTypes.func,
  fontSize: PropTypes.number,
  placeholder: PropTypes.string,
  sx: PropTypes.oneOfType([PropTypes.object, PropTypes.array, PropTypes.func])
};
