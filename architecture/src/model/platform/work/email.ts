import type { Module } from '../../types'
import { call, fact, inZone, nodes, rel, reply, send } from '../../build'

export const emailModule: Module = {
  id: 'email',
  title: 'Email',
  group: 'Work and reach',
  icon: 'mail',
  summary: 'The one message the admin server mails, an invitation, and how it does without a mail provider.',
  artifacts: [
    {
      type: 'graph',
      id: 'structure',
      title: 'Structure',
      summary: 'The invitation is stored before anything is mailed, and mail is only one way to pass the link on. So the sender behind the interface can be a real one or none.',
      zones: [{ id: 'z-product' }, { id: 'z-data' }],
      nodes: [
        ...nodes('user'),
        ...inZone('z-product', 'wk-invitations', 'wk-email-sender', 'wk-email-noop'),
        ...inZone('z-data', 'admin-store'),
        ...nodes('wk-email-smtp', 'wk-invitee'),
      ],
      relations: [
        rel('invite', 'user', 'wk-invitations', 'invites', 'An administrator, with an address, roles and a lifetime.'),
        rel('store', 'wk-invitations', 'admin-store', 'stores first', 'The answer already holds the invitation and its token.'),
        rel('send', 'wk-invitations', 'wk-email-sender', 'then sends', 'Apart from the request, with 15 seconds.'),
        rel('smtp', 'wk-email-sender', 'wk-email-smtp', 'when configured', 'Text and HTML in one message, with a link to accept.'),
        rel('noop', 'wk-email-sender', 'wk-email-noop', 'otherwise', 'Also when the SMTP sender cannot be made.'),
        rel('mail', 'wk-email-smtp', 'wk-invitee', 'delivers', 'The link carries the token.'),
        rel('hand', 'user', 'wk-invitee', 'passes the link on', 'The console shows it to the administrator, provider or not.', { flip: true }),
      ],
    },
    {
      type: 'sequence',
      id: 'invitation',
      title: 'An invitation',
      summary: 'A mail provider that is slow or down never fails the request. The administrator has the invitation either way.',
      participants: ['user', 'wk-invitations', 'wk-email-sender', 'wk-email-smtp', 'wk-invitee'],
      messages: [
        call('user', 'wk-invitations', 'POST invitations', 'An administrator. Only a super administrator may name another account.'),
        reply('wk-invitations', 'user', '201', 'Stored and answered.'),
        send('wk-invitations', 'wk-email-sender', 'SendInvitation', 'In the background. A failure is logged with the invitation\'s id and address.'),
        call('wk-email-sender', 'wk-email-smtp', 'submit', 'Signed in, as the configured sender.'),
        send('wk-email-smtp', 'wk-invitee', 'message', 'Who invites, until when, and the link.'),
        call('wk-invitee', 'wk-invitations', 'lookup, then redeem', 'The token goes in the body of each request, so it is in no address the server logs.'),
      ],
      frames: [{ tag: 'if', title: 'SMTP is configured', from: 3, to: 4 }],
    },
    {
      type: 'reference',
      id: 'keys',
      title: 'Settings',
      summary: 'Mail is on when the first five are all set. One missing, and the no-op sender is used.',
      columns: [
        { key: 'key', label: 'Key', mono: true },
        { key: 'sets', label: 'Sets' },
      ],
      rows: [
        { id: 'host', cells: { key: 'smtp_host', sets: 'The mail server' }, summary: 'Needed.' },
        { id: 'user', cells: { key: 'smtp_username', sets: 'The sign-in name' }, summary: 'Needed.' },
        { id: 'password', cells: { key: 'smtp_password', sets: 'The password' }, summary: 'Needed. A secret in the configuration file.' },
        { id: 'from', cells: { key: 'smtp_from', sets: 'The sender\'s address' }, summary: 'Needed.' },
        { id: 'accept', cells: { key: 'invite_accept_url', sets: 'The page that takes an invitation' }, summary: 'Needed. The token is added to it as a query parameter.' },
        { id: 'port', cells: { key: 'smtp_port', sets: 'The port' }, summary: 'The submission port when unset.', facts: [fact('Default', '587')] },
        { id: 'name', cells: { key: 'smtp_from_name', sets: 'The sender\'s name' }, summary: 'Shown by the mail program.' },
        { id: 'app', cells: { key: 'app_display_name', sets: 'The product\'s name in the message' }, summary: 'BlackBox when unset.' },
      ],
    },
  ],
}
