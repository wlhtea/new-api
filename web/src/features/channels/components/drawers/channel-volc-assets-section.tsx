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
import { useFormContext, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import {
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'

import { CHANNEL_TYPE_VOLC_ASSETS } from '../../constants'
import type { ChannelFormValues } from '../../lib'

export const VOLC_ASSETS_API_VERSION = '2026-01-12'
const VOLC_ASSETS_API_VERSIONS: Record<string, string> = {
  ark: '2024-01-01',
  dramart: VOLC_ASSETS_API_VERSION,
}

export function ChannelVolcAssetsSection({ disabled = false }) {
  const { t } = useTranslation()
  const form = useFormContext<ChannelFormValues>()
  const type = useWatch({ control: form.control, name: 'type' })
  const protocol = useWatch({ control: form.control, name: 'protocol' })
  const apiVersion = VOLC_ASSETS_API_VERSIONS[protocol || ''] || '—'

  if (type !== CHANNEL_TYPE_VOLC_ASSETS) return null

  return (
    <section
      className='border-border/60 space-y-4 rounded-lg border p-4'
      aria-label={t('VolcAssets protocol settings')}
    >
      <div>
        <h3 className='text-sm font-medium'>
          {t('VolcAssets protocol settings')}
        </h3>
        <p className='text-muted-foreground mt-1 text-xs'>
          {t(
            'Configure Ark or Dramart for this channel. These options apply only to VolcAssets.'
          )}
        </p>
      </div>

      <div className='grid gap-4 sm:grid-cols-2'>
        <FormField
          control={form.control}
          name='protocol'
          render={({ field }) => {
            const value = field.value || 'dramart'
            const knownProtocol = value === 'ark' || value === 'dramart'
            return (
              <FormItem>
                <FormLabel>{t('Protocol')}</FormLabel>
                <Select
                  value={value}
                  disabled={disabled}
                  items={[
                    { value: 'dramart', label: 'Dramart' },
                    { value: 'ark', label: 'Ark' },
                    ...(knownProtocol ? [] : [{ value, label: value }]),
                  ]}
                  onValueChange={(nextProtocol) => {
                    field.onChange(nextProtocol)
                    if (!form.getValues('region')?.trim()) {
                      form.setValue('region', 'cn-beijing', {
                        shouldDirty: true,
                      })
                    }
                  }}
                >
                  <FormControl>
                    <SelectTrigger
                      data-testid='volc-protocol'
                      className='w-full'
                    >
                      <SelectValue />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent>
                    <SelectItem value='dramart'>Dramart</SelectItem>
                    <SelectItem value='ark'>Ark</SelectItem>
                    {!knownProtocol && (
                      <SelectItem value={value}>{value}</SelectItem>
                    )}
                  </SelectContent>
                </Select>
                <FormMessage />
              </FormItem>
            )
          }}
        />

        <FormField
          control={form.control}
          name='region'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Region')}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  value={field.value || ''}
                  disabled={disabled}
                  placeholder='cn-beijing'
                  data-testid='volc-region'
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={form.control}
          name='project_name'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Project Name')}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  value={field.value || ''}
                  disabled={disabled}
                  data-testid='volc-project-name'
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={form.control}
          name='backend_id'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Backend ID')}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  value={field.value || ''}
                  disabled={disabled}
                  data-testid='volc-backend-id'
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
      </div>

      <FormItem>
        <FormLabel htmlFor='volc-assets-version'>{t('Version')}</FormLabel>
        <Input
          id='volc-assets-version'
          data-testid='volc-version'
          readOnly
          value={apiVersion}
          className='bg-muted/40 text-muted-foreground font-mono'
        />
        <FormDescription>
          {t('The VolcAssets API version is fixed for this integration.')}
        </FormDescription>
      </FormItem>

      <div className='grid gap-4 sm:grid-cols-2'>
        <FormField
          control={form.control}
          name='allow_asset_update'
          render={({ field }) => (
            <FormItem className='flex items-center justify-between gap-3 rounded-md border p-3'>
              <FormLabel>{t('Allow asset updates')}</FormLabel>
              <FormControl>
                <Switch
                  checked={field.value === true}
                  disabled={disabled}
                  onCheckedChange={field.onChange}
                />
              </FormControl>
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='allow_asset_delete'
          render={({ field }) => (
            <FormItem className='flex items-center justify-between gap-3 rounded-md border p-3'>
              <FormLabel>{t('Allow asset deletion')}</FormLabel>
              <FormControl>
                <Switch
                  checked={field.value === true}
                  disabled={disabled}
                  onCheckedChange={field.onChange}
                />
              </FormControl>
            </FormItem>
          )}
        />
      </div>
    </section>
  )
}
