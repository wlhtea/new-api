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
import { Copy, RefreshCw } from 'lucide-react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { copyToClipboard } from '@/lib/copy-to-clipboard'
import { getServerErrorMessage } from '@/lib/server-error-message'

import {
  fetchVolcCredential,
  regenerateVolcCredential,
  type VolcCredential,
} from '../../api'

type VolcCredentialDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  tokenId?: number
}

export function VolcCredentialDialog({
  open,
  onOpenChange,
  tokenId,
}: VolcCredentialDialogProps) {
  const { t } = useTranslation()
  const [credential, setCredential] = useState<VolcCredential | null>(null)
  const [isLoading, setIsLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [rotateOpen, setRotateOpen] = useState(false)
  const [isRotating, setIsRotating] = useState(false)
  const requestEpoch = useRef(0)
  const rotatingRef = useRef(false)

  const clearCredential = useCallback(() => {
    requestEpoch.current += 1
    rotatingRef.current = false
    setCredential(null)
    setError(null)
    setIsLoading(false)
    setRotateOpen(false)
    setIsRotating(false)
  }, [])

  const loadCredential = useCallback(async () => {
    if (!tokenId || rotatingRef.current) return
    const epoch = ++requestEpoch.current
    setCredential(null)
    setError(null)
    setIsLoading(true)
    try {
      const response = await fetchVolcCredential(tokenId)
      if (!response.success || !response.data) {
        throw new Error(response.message || t('Failed to load Volc AK/SK'))
      }
      if (requestEpoch.current === epoch) {
        setCredential(response.data)
      }
    } catch (requestError) {
      if (requestEpoch.current === epoch) {
        setError(
          getServerErrorMessage(
            requestError,
            t('Failed to load Volc AK/SK. Please try again.')
          )
        )
      }
    } finally {
      if (requestEpoch.current === epoch) setIsLoading(false)
    }
  }, [t, tokenId])

  const loadCredentialRef = useRef(loadCredential)
  useEffect(() => {
    loadCredentialRef.current = loadCredential
  }, [loadCredential])

  useEffect(() => {
    clearCredential()
    if (open && tokenId) {
      void loadCredentialRef.current()
    }
    return () => {
      requestEpoch.current += 1
    }
  }, [clearCredential, open, tokenId])

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen && rotatingRef.current) return
    if (!nextOpen) clearCredential()
    onOpenChange(nextOpen)
  }

  const handleRotateOpenChange = (nextOpen: boolean) => {
    if (!nextOpen && rotatingRef.current) return
    setRotateOpen(nextOpen)
  }

  const rotateCredential = async () => {
    if (!tokenId || rotatingRef.current) return
    const epoch = ++requestEpoch.current
    rotatingRef.current = true
    setIsRotating(true)
    setCredential(null)
    setError(null)
    setIsLoading(false)
    try {
      const response = await regenerateVolcCredential(tokenId)
      if (!response.success || !response.data) {
        throw new Error(response.message || t('Failed to rotate Volc AK/SK'))
      }
      if (requestEpoch.current === epoch) {
        setCredential(response.data)
        setRotateOpen(false)
        toast.success(t('Volc AK/SK rotated'))
      }
    } catch (requestError) {
      if (requestEpoch.current === epoch) {
        toast.error(
          getServerErrorMessage(
            requestError,
            t('Failed to rotate Volc AK/SK. Please try again.')
          )
        )
      }
    } finally {
      if (requestEpoch.current === epoch) {
        rotatingRef.current = false
        setIsRotating(false)
      }
    }
  }

  const copyValue = async (value: string) => {
    const copied = await copyToClipboard(value)
    if (copied) {
      toast.success(t('Copied'))
    } else {
      toast.error(t('Failed to copy'))
    }
  }

  const renderContent = () => {
    if (isLoading) {
      return <LoadingState message={t('Loading Volc AK/SK...')} />
    }
    if (error) {
      return (
        <ErrorState
          title={t('Failed to load Volc AK/SK')}
          description={error}
          onRetry={() => void loadCredential()}
        />
      )
    }
    if (!credential) return null

    return (
      <div className='space-y-4'>
        <div className='space-y-2'>
          <label htmlFor='volc-access-key'>{t('Access Key (AK)')}</label>
          <div className='flex gap-2'>
            <Input
              id='volc-access-key'
              data-testid='volc-access-key'
              readOnly
              value={credential.access_key}
              className='font-mono'
            />
            <Button
              type='button'
              variant='outline'
              size='icon'
              aria-label={t('Copy AK')}
              onClick={() => void copyValue(credential.access_key)}
            >
              <Copy />
            </Button>
          </div>
        </div>
        <div className='space-y-2'>
          <label htmlFor='volc-secret-key'>{t('Secret Key (SK)')}</label>
          <div className='flex gap-2'>
            <Input
              id='volc-secret-key'
              data-testid='volc-secret-key'
              readOnly
              value={credential.secret_key}
              className='font-mono'
            />
            <Button
              type='button'
              variant='outline'
              size='icon'
              aria-label={t('Copy SK')}
              onClick={() => void copyValue(credential.secret_key)}
            >
              <Copy />
            </Button>
          </div>
        </div>
      </div>
    )
  }

  return (
    <>
      <Dialog open={open} onOpenChange={handleOpenChange}>
        <DialogContent className='sm:max-w-lg' showCloseButton={!isRotating}>
          <DialogHeader>
            <DialogTitle>{t('Volc AK/SK')}</DialogTitle>
            <DialogDescription>
              {t(
                'Use this virtual API key to obtain the complete Volcengine AK/SK. The secret is available only in this dialog.'
              )}
            </DialogDescription>
          </DialogHeader>

          {renderContent()}

          <DialogFooter>
            {credential && (
              <Button
                type='button'
                variant='outline'
                disabled={isRotating}
                onClick={() => setRotateOpen(true)}
              >
                <RefreshCw
                  className={isRotating ? 'animate-spin' : undefined}
                />
                {t('Rotate AK/SK')}
              </Button>
            )}
            <Button
              type='button'
              variant='outline'
              disabled={isRotating}
              onClick={() => handleOpenChange(false)}
            >
              {t('Close')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={rotateOpen}
        onOpenChange={handleRotateOpenChange}
        title={t('Rotate Volc AK/SK?')}
        desc={t(
          'The current AK/SK will stop working. Copy the new credentials immediately after rotation.'
        )}
        confirmText={t('Rotate')}
        destructive
        isLoading={isRotating}
        handleConfirm={rotateCredential}
      />
    </>
  )
}
