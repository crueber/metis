-- Allow explicit deny ('none') in page_acl.role per 08-permissions-and-security.md.
ALTER TABLE page_acl DROP CONSTRAINT IF EXISTS page_acl_role_check;
ALTER TABLE page_acl ADD CONSTRAINT page_acl_role_check CHECK (role IN ('full','edit','comment','view','none'));
