import { useTranslation } from 'react-i18next';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import MainCard from 'ui-component/cards/MainCard';
import useConfig from 'hooks/useConfig';

export const StarReminderCard = () => null;

export const ReleaseLogPanel = () => {
  const { t } = useTranslation();
  const { version } = useConfig();

  return (
    <MainCard title={t('dashboard.default.releases.title')}>
      <Stack spacing={1.5}>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
          <Typography variant="subtitle1" fontWeight={600}>
            ParaSpace
          </Typography>
          {version && <Chip size="small" color="primary" variant="outlined" label={version} />}
        </Box>
        <Typography variant="body2" color="text.secondary">
          {t('dashboard.default.releases.noReleases')}
        </Typography>
      </Stack>
    </MainCard>
  );
};
