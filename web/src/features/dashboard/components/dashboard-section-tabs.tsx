/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useNavigate } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'

import {
  DASHBOARD_SECTION_IDS,
  getDashboardSectionMeta,
  type DashboardSectionId,
} from '../section-registry'

export function DashboardSectionTabs(props: { section: DashboardSectionId }) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  return (
    <Tabs
      value={props.section}
      onValueChange={(value) => {
        void navigate({
          to: '/dashboard/$section',
          params: { section: value as DashboardSectionId },
        })
      }}
    >
      <TabsList className='max-w-full flex-wrap justify-start group-data-horizontal/tabs:h-auto'>
        {DASHBOARD_SECTION_IDS.filter((section) => section !== 'overview').map(
          (section) => (
            <TabsTrigger key={section} value={section}>
              {t(getDashboardSectionMeta(section).titleKey)}
            </TabsTrigger>
          )
        )}
      </TabsList>
    </Tabs>
  )
}
