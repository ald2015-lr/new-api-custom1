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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useEffect, useId, type ChangeEvent, type ReactNode } from 'react'
import { useForm, type Control, type Resolver } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { getPasskeyStatus } from '@/features/auth/passkey/api'
import { get2FAStatus } from '@/features/security/api'
import {
  getServerErrorMessage,
  getServerErrorSources,
  isAnswerMissing,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { getClientIpDiagnostics } from '../api'
import {
  SettingsForm,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useMailTestedUpdate } from '../hooks/use-mail-tested-update'
import { integerRangeSchema } from '../utils/numeric-field'

const botProtectionSchema = z.object({
  TurnstileCheckEnabled: z.boolean(),
  TurnstileSiteKey: z.string().optional(),
  TurnstileSecretKey: z.string().optional(),
  RegisterCaptchaEnabled: z.boolean(),
  RegisterIPRateLimitEnabled: z.boolean(),
  RegisterIPRateLimitNum: integerRangeSchema(
    1,
    1000,
    'Registration rate limit count must be an integer between 1 and 1000'
  ),
  RegisterIPRateLimitMinutes: integerRangeSchema(
    1,
    1440,
    'Registration rate limit window must be an integer between 1 and 1440 minutes'
  ),
  PasswordResetCaptchaEnabled: z.boolean(),
  PasswordResetEmailLimitEnabled: z.boolean(),
  PasswordResetEmailCooldownSeconds: integerRangeSchema(
    30,
    3600,
    'Password reset email cooldown must be an integer between 30 and 3600 seconds'
  ),
  PasswordResetEmailDailyMax: integerRangeSchema(
    1,
    100,
    'Password reset email limit must be an integer between 1 and 100 per day'
  ),
  PasswordResetLinkValidMinutes: integerRangeSchema(
    5,
    120,
    'Password reset link validity must be an integer between 5 and 120 minutes'
  ),
  LoginCaptchaEnabled: z.boolean(),
  LoginLockoutEnabled: z.boolean(),
  LoginLockoutMaxFailures: integerRangeSchema(
    3,
    100,
    'Login lockout failure count must be an integer between 3 and 100'
  ),
  LoginLockoutMinutes: integerRangeSchema(
    1,
    1440,
    'Login lockout duration must be an integer between 1 and 1440 minutes'
  ),
  LoginEmailCodeEnabled: z.boolean(),
  LoginEmailCodeTrustMinutes: integerRangeSchema(
    0,
    1440,
    'The time without a new sign-in code must be an integer between 0 and 1440 minutes'
  ),
})

/** The one refusal of this form about another setting than the email code. */
const TURNSTILE_INCOMPLETE =
  'Cannot enable Turnstile verification. Enter the Turnstile settings first.'

type BotProtectionFormValues = z.infer<typeof botProtectionSchema>

type BotProtectionSectionProps = {
  defaultValues: BotProtectionFormValues
}

type SwitchName =
  | 'TurnstileCheckEnabled'
  | 'RegisterCaptchaEnabled'
  | 'RegisterIPRateLimitEnabled'
  | 'PasswordResetCaptchaEnabled'
  | 'PasswordResetEmailLimitEnabled'
  | 'LoginCaptchaEnabled'
  | 'LoginLockoutEnabled'
  | 'LoginEmailCodeEnabled'

type NumberName =
  | 'RegisterIPRateLimitNum'
  | 'RegisterIPRateLimitMinutes'
  | 'PasswordResetEmailCooldownSeconds'
  | 'PasswordResetEmailDailyMax'
  | 'PasswordResetLinkValidMinutes'
  | 'LoginLockoutMaxFailures'
  | 'LoginLockoutMinutes'
  | 'LoginEmailCodeTrustMinutes'

/** An emptied number input stays empty instead of becoming NaN. */
function numberInputValue(event: ChangeEvent<HTMLInputElement>): number | '' {
  const value = event.currentTarget.valueAsNumber
  return Number.isNaN(value) ? '' : value
}

/** A protection switch with what it does under its name. */
function ProtectionSwitch(props: {
  control: Control<BotProtectionFormValues>
  name: SwitchName
  label: string
  description: string
  /** Id of a further text about the switch. */
  describedBy?: string
}) {
  return (
    <FormField
      control={props.control}
      name={props.name}
      render={({ field }) => (
        <SettingsSwitchItem>
          <SettingsSwitchContent>
            <FormLabel>{props.label}</FormLabel>
            <FormDescription>{props.description}</FormDescription>
            <FormMessage />
          </SettingsSwitchContent>
          <FormControl describedBy={props.describedBy}>
            <Switch checked={field.value} onCheckedChange={field.onChange} />
          </FormControl>
        </SettingsSwitchItem>
      )}
    />
  )
}

/**
 * A whole number setting. Top-aligned, so both inputs of a row line up
 * whatever the length of their descriptions.
 */
function ProtectionNumberInput(props: {
  control: Control<BotProtectionFormValues>
  name: NumberName
  label: string
  description: string
  min: number
  max: number
}) {
  return (
    <FormField
      control={props.control}
      name={props.name}
      render={({ field }) => (
        <FormItem className='self-start'>
          <FormLabel>{props.label}</FormLabel>
          <FormControl>
            <Input
              type='number'
              min={props.min}
              max={props.max}
              step={1}
              value={field.value ?? ''}
              onChange={(event) => field.onChange(numberInputValue(event))}
              name={field.name}
              onBlur={field.onBlur}
              ref={field.ref}
            />
          </FormControl>
          <FormDescription>{props.description}</FormDescription>
          <FormMessage />
        </FormItem>
      )}
    />
  )
}

/**
 * The address the server sees for the admin. Per-IP limits only work when it
 * is the admin's real public address, not a reverse proxy in front of it.
 */
function ClientIpDiagnostic() {
  const { t } = useTranslation()
  const { data, isError } = useQuery({
    queryKey: ['system-settings', 'client-ip'],
    queryFn: getClientIpDiagnostics,
    retry: false,
    meta: { errorToast: false },
  })

  let address: ReactNode = t('Loading...')
  let proxies = ''
  if (data) {
    address = <code className='font-mono'>{data.ip || t('Unknown')}</code>
    proxies = data.trusted_proxies_configured
      ? t('TRUSTED_PROXIES is configured.')
      : t(
          'TRUSTED_PROXIES is not configured, so only loopback and private network proxies are trusted.'
        )
  } else if (isError) {
    address = t('Unknown')
  }

  return (
    <>
      {data?.trusted_proxies_catch_all ? (
        <Alert variant='destructive'>
          <AlertTitle>{t('TRUSTED_PROXIES trusts every address')}</AlertTitle>
          <AlertDescription>
            {t(
              'Any client can forge its IP address with X-Forwarded-For, so the registration IP limit and the login rate limit can be bypassed. List only the addresses of your own proxies.'
            )}
          </AlertDescription>
        </Alert>
      ) : null}
      <Alert>
        <AlertTitle>
          {t('The IP address the server sees for you')}: {address}
        </AlertTitle>
        <AlertDescription>
          {proxies ? <p>{proxies}</p> : null}
          <p>
            {t(
              'Compare it with your real public IP before turning on the IP limit. If it shows a reverse proxy or CDN address instead, all visitors share one limit and registration can be blocked for everyone: list those proxies in TRUSTED_PROXIES and make them forward the client address in X-Forwarded-For first.'
            )}
          </p>
          <p>
            {t(
              'TRUSTED_PROXIES replaces the built-in loopback and private network defaults. List only the addresses of your own proxies, never 0.0.0.0/0 or ::/0.'
            )}
          </p>
        </AlertDescription>
      </Alert>
    </>
  )
}

/** Whether the administrator could sign in without mail; undefined if unknown. */
function useSignsInWithoutMail(): boolean | undefined {
  const userId = useAuthStore((state) => state.auth.user?.id)
  const { data } = useQuery({
    queryKey: ['system-settings', 'signs-in-without-mail', userId],
    queryFn: async () => {
      const [twoFactor, passkey] = await Promise.all([
        get2FAStatus(),
        getPasskeyStatus(),
      ])
      return twoFactor.enabled || requireServerSuccess(passkey).data?.enabled
    },
    retry: false,
    meta: { errorToast: false },
  })
  return data
}

/** What the site owner has to know before every sign-in needs a mail. */
function LoginEmailCodeNote(props: { id: string }) {
  const { t } = useTranslation()
  const signsInWithoutMail = useSignsInWithoutMail()
  return (
    <Alert id={props.id} role='note'>
      <AlertTitle>{t('Before you turn this on')}</AlertTitle>
      <AlertDescription>
        <ul className='list-disc space-y-1 ps-4'>
          <li>
            {t(
              'If the mail service breaks down or its quota is used up, nobody without two-factor authentication or a passkey can sign in, you included. Set one of them up for your own account first.'
            )}
            {signsInWithoutMail === false && (
              <strong className='text-destructive block font-medium'>
                {t('Your account has neither of them yet.')}{' '}
                <Link to='/security'>{t('Set it up now')}</Link>
              </strong>
            )}
          </li>
          <li>
            {t(
              'With several servers, update all of them first, and check on each that it can send emails: the test email proves it only for this one. Sign-in pages opened before the update have to be refreshed.'
            )}
          </li>
          <li>
            {t(
              'Every such sign-in sends an email. Check that the daily quota of your mail service is large enough.'
            )}
          </li>
          <li>
            {t(
              'An account without an email address has to add one before it can sign in.'
            )}
          </li>
          <li>
            {t(
              'An account with two-factor authentication or a passkey uses that instead and gets no email.'
            )}
          </li>
          <li>
            {t(
              'An existing account whose address your email rules refuse (allowed domains, QQ number only, no aliases) has to change it at its next sign-in: first a code to the old address, then one to the new address.'
            )}
          </li>
          <li>
            {t(
              'Somebody who cannot receive the email, or can no longer read the old address, cannot sign in until an administrator changes it: Users → Edit → Binding Information → Email → Change.'
            )}
          </li>
          <li>
            {t(
              'Whoever is signed in stays signed in, and API keys keep working.'
            )}
          </li>
          <li>
            {t(
              'Saving it as on first sends a test email with a code to your own address. It stays off until you enter that code.'
            )}
          </li>
        </ul>
      </AlertDescription>
    </Alert>
  )
}

export function BotProtectionSection({
  defaultValues,
}: BotProtectionSectionProps) {
  const { t } = useTranslation()
  const emailCodeNoteId = useId()

  const form = useForm<BotProtectionFormValues>({
    resolver: zodResolver(botProtectionSchema) as Resolver<
      BotProtectionFormValues,
      unknown,
      BotProtectionFormValues
    >,
    defaultValues,
  })

  useEffect(() => {
    form.reset(defaultValues)
  }, [defaultValues, form])

  // The server turns the email code on only with the code of a test mail. Its
  // refusal is shown at that switch, which is then off as before.
  const { updateOption, mailTestDialog } = useMailTestedUpdate(
    (error, request) => {
      const turnedOn = [request]
        .flat()
        .some(
          (option) => option.key === 'LoginEmailCodeEnabled' && option.value
        )
      const aboutTurnstile = getServerErrorSources(error).some(
        (source) => source.message_key === TURNSTILE_INCOMPLETE
      )
      if (!turnedOn || aboutTurnstile || isAnswerMissing(error)) return false
      form.setValue('LoginEmailCodeEnabled', false)
      form.setError('LoginEmailCodeEnabled', {
        type: 'server',
        message: `${t('Nothing was saved.')} ${getServerErrorMessage(error)}`,
      })
      return true
    }
  )

  const onSubmit = async (data: BotProtectionFormValues) => {
    const updates = Object.entries(data).filter(
      ([key, value]) =>
        value !== defaultValues[key as keyof BotProtectionFormValues]
    )
    if (updates.length === 0) return
    // Together: a switch is never on without the settings it relies on.
    try {
      await updateOption.mutateAsync(
        updates.map(([key, value]) => ({ key, value: value ?? '' }))
      )
    } catch {
      // Already shown by the mutation; the changes stay in the form.
    }
  }

  return (
    <SettingsSection title={t('Bot Protection')}>
      {mailTestDialog}
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)} autoComplete='off'>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={updateOption.isPending}
          />
          <ProtectionSwitch
            control={form.control}
            name='TurnstileCheckEnabled'
            label={t('Enable Turnstile')}
            description={t(
              'Optional. Cloudflare Turnstile often fails to load for visitors in mainland China, so do not rely on it there: the image captchas, the reset email limit and the login lockout below work without it.'
            )}
          />

          <FormField
            control={form.control}
            name='TurnstileSiteKey'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Site Key')}</FormLabel>
                <FormControl>
                  <Input
                    placeholder={t('Your Turnstile site key')}
                    autoComplete='off'
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='TurnstileSecretKey'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Secret Key')}</FormLabel>
                <FormControl>
                  <Input
                    type='password'
                    placeholder={t('Your Turnstile secret key')}
                    autoComplete='new-password'
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          <ProtectionSwitch
            control={form.control}
            name='RegisterCaptchaEnabled'
            label={t('Registration captcha')}
            description={t(
              'Ask for an image captcha of 6 letters and digits before a registration email code is sent, or when registering if email verification is off.'
            )}
          />

          <ProtectionSwitch
            control={form.control}
            name='RegisterIPRateLimitEnabled'
            label={t('Registration IP rate limit')}
            description={t(
              'Limits registration submissions and registration email code requests per IP, counted separately. New accounts created through third-party login count as registrations. Client IPs are only correct behind a properly configured reverse proxy and TRUSTED_PROXIES.'
            )}
          />

          <ProtectionNumberInput
            control={form.control}
            name='RegisterIPRateLimitNum'
            label={t('Requests per IP')}
            description={t(
              'Allowed in each time window, for registrations and for email codes alike'
            )}
            min={1}
            max={1000}
          />

          <ProtectionNumberInput
            control={form.control}
            name='RegisterIPRateLimitMinutes'
            label={t('Time window (minutes)')}
            description={t(
              "Captcha images are limited per IP too. While this limit is on: six times the requests per IP in this window (at least 30), plus three for each request the server's critical rate limit allows while the login or password reset captcha is on. While it is off and any captcha is on: three images per such request (60 per 20 minutes by default)."
            )}
            min={1}
            max={1440}
          />

          <ClientIpDiagnostic />

          <ProtectionSwitch
            control={form.control}
            name='PasswordResetCaptchaEnabled'
            label={t('Password reset captcha')}
            description={t(
              'Ask for an image captcha of 6 letters and digits on the forgot password page before a reset email is sent.'
            )}
          />

          <ProtectionSwitch
            control={form.control}
            name='PasswordResetEmailLimitEnabled'
            label={t('Password reset email limit')}
            description={t(
              'Per email address, whether or not an account uses it: at most one reset email per cooldown and at most the daily maximum in any 24 hours. Refused requests send nothing and do not count. Anyone can use up an address\'s daily emails; its owner then waits, or an administrator clears it with "Unlock login".'
            )}
          />

          <ProtectionNumberInput
            control={form.control}
            name='PasswordResetEmailCooldownSeconds'
            label={t('Cooldown (seconds)')}
            description={t(
              'Time between two reset emails to one address, 30 to 3600'
            )}
            min={30}
            max={3600}
          />

          <ProtectionNumberInput
            control={form.control}
            name='PasswordResetEmailDailyMax'
            label={t('Emails per address in 24 hours')}
            description={t('Counted over a rolling 24 hours, 1 to 100')}
            min={1}
            max={100}
          />

          <ProtectionNumberInput
            control={form.control}
            name='PasswordResetLinkValidMinutes'
            label={t('Reset link validity (minutes)')}
            description={t(
              'How long a reset link works after it is sent, 5 to 120. Each link works once; earlier links keep working until they expire, and a successful reset or a password change ends every outstanding link. Links already sent keep the validity they were sent with.'
            )}
            min={5}
            max={120}
          />

          <ProtectionSwitch
            control={form.control}
            name='LoginCaptchaEnabled'
            label={t('Login captcha')}
            description={t(
              'Ask for an image captcha of 6 letters and digits on every password login. Scripts and apps that sign in with a username and password through the API stop working while it is on; API keys are not affected.'
            )}
          />

          <ProtectionSwitch
            control={form.control}
            name='LoginLockoutEnabled'
            label={t('Login lockout')}
            description={t(
              'After too many wrong passwords for one account or one typed name, password login is refused for a while, even with the right password. A completed sign-in by any method (for example with a passkey), a password reset through the email link or "Unlock login" in user management ends it early. Passkey and third-party login are not locked, so a passkey bound to the administrator account (with passkey login enabled) is the way in while it is locked. Two-factor authentication stops a guessed password but does not lift a lock.'
            )}
          />

          <ProtectionNumberInput
            control={form.control}
            name='LoginLockoutMaxFailures'
            label={t('Failed attempts before locking')}
            description={t(
              'Wrong passwords counted within the lock duration, 3 to 100'
            )}
            min={3}
            max={100}
          />

          <ProtectionNumberInput
            control={form.control}
            name='LoginLockoutMinutes'
            label={t('Lock duration (minutes)')}
            description={t(
              'Also the window in which failures are counted, 1 to 1440'
            )}
            min={1}
            max={1440}
          />

          <ProtectionSwitch
            control={form.control}
            name='LoginEmailCodeEnabled'
            label={t('Email code on sign-in')}
            description={t(
              "After the right password, or a third-party login, a sign-in also needs a 6-digit code sent to the account's email address. Somebody who guessed a password does not get in without it."
            )}
            describedBy={emailCodeNoteId}
          />

          <LoginEmailCodeNote id={emailCodeNoteId} />

          <ProtectionNumberInput
            control={form.control}
            name='LoginEmailCodeTrustMinutes'
            label={t('Same browser is not asked again for (minutes)')}
            description={t(
              'Counted from the right code, for the same account, also after signing out, 0 to 1440. 0 asks for a code on every sign-in.'
            )}
            min={0}
            max={1440}
          />
        </SettingsForm>
      </Form>
    </SettingsSection>
  )
}
