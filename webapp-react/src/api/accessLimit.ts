import { del, get, post, put } from './client'

interface SiteRule {
  id: string
  site_id: string
  name: string
  enabled: boolean
  sort_order: number
  created_at: string
  updated_at: string
}

export interface AuthRule extends SiteRule {
  path: string
  username: string
  account_ids: string[]
  accounts: AuthAccount[]
}

export interface AuthAccount {
  id: string
  scope: 'global' | 'site'
  site_id?: string
  username: string
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface DenyRule extends SiteRule {
  extension_pattern: string
  path_pattern: string
}

export interface AuthRuleRequest {
  name?: string
  path?: string
  account_ids?: string[]
  enabled?: boolean
}

export interface AuthAccountRequest {
  scope?: 'global' | 'site'
  site_id?: string
  username?: string
  password?: string
  enabled?: boolean
}

export type DenyRuleRequest = Partial<Pick<DenyRule, 'name' | 'extension_pattern' | 'path_pattern' | 'enabled'>>

export interface IPLimitRule extends SiteRule {
  rule_type: 'allow' | 'deny'
  ips: string[]
}

export interface IPLimitRuleRequest {
  name?: string
  rule_type?: 'allow' | 'deny'
  ips_text?: string
  enabled?: boolean
}

export interface HotlinkRule extends SiteRule {
  extensions: string[]
  referers: string[]
  allow_empty_referer: boolean
  block_status: 403 | 404 | 444
}

export type HotlinkRuleRequest = Partial<Pick<HotlinkRule, 'name' | 'enabled' | 'extensions' | 'referers' | 'allow_empty_referer' | 'block_status'>>

// 创建时必填的字段在局部更新时可以省略。
function siteResource<T, Input, RequiredKeys extends keyof Input = never>(resource: string) {
  const path = (siteId: string) => `/sites/${siteId}/${resource}`
  return {
    list: (siteId: string) => get<T[]>(path(siteId)),
    create: (siteId: string, data: Input & Required<Pick<Input, RequiredKeys>>) => post<T>(path(siteId), data),
    update: (siteId: string, id: string, data: Input) => put<T>(`${path(siteId)}/${id}`, data),
    remove: (siteId: string, id: string) => del<{ deleted: boolean }>(`${path(siteId)}/${id}`),
  }
}

export const {
  list: listAuthAccounts, create: createAuthAccount, update: updateAuthAccount, remove: deleteAuthAccount,
} = siteResource<AuthAccount, AuthAccountRequest, 'scope' | 'username' | 'password'>('auth-accounts')

export const {
  list: listAuthRules, create: createAuthRule, update: updateAuthRule, remove: deleteAuthRule,
} = siteResource<AuthRule, AuthRuleRequest, 'name' | 'path' | 'account_ids'>('auth-rules')

export const {
  list: listDenyRules, create: createDenyRule, update: updateDenyRule, remove: deleteDenyRule,
} = siteResource<DenyRule, DenyRuleRequest, 'name' | 'extension_pattern' | 'path_pattern'>('deny-rules')

export const {
  list: listIPLimitRules, create: createIPLimitRule, update: updateIPLimitRule, remove: deleteIPLimitRule,
} = siteResource<IPLimitRule, IPLimitRuleRequest, 'name' | 'rule_type' | 'ips_text'>('ip-limit-rules')

export const {
  list: listHotlinkRules, create: createHotlinkRule, update: updateHotlinkRule, remove: deleteHotlinkRule,
} = siteResource<HotlinkRule, HotlinkRuleRequest>('hotlink-rules')
