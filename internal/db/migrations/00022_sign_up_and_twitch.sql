-- +goose Up
-- A new account from a sign-in provider now confirms its address first; when
-- the person picks a different address it is verified by a 'sign_up' link.
-- Twitch can be linked to an account and then used to sign in.
ALTER TABLE sign_in_links DROP CONSTRAINT sign_in_links_purpose_check;
ALTER TABLE sign_in_links ADD CONSTRAINT sign_in_links_purpose_check
    CHECK (purpose IN ('sign_in','confirm','email_change_old','email_change_new','sign_up'));
ALTER TABLE sign_in_identities DROP CONSTRAINT sign_in_identities_provider_check;
ALTER TABLE sign_in_identities ADD CONSTRAINT sign_in_identities_provider_check
    CHECK (provider IN ('email','google','discord','twitch'));

-- +goose Down
DELETE FROM sign_in_identities WHERE provider = 'twitch';
DELETE FROM sign_in_links WHERE purpose = 'sign_up';
ALTER TABLE sign_in_identities DROP CONSTRAINT sign_in_identities_provider_check;
ALTER TABLE sign_in_identities ADD CONSTRAINT sign_in_identities_provider_check
    CHECK (provider IN ('email','google','discord'));
ALTER TABLE sign_in_links DROP CONSTRAINT sign_in_links_purpose_check;
ALTER TABLE sign_in_links ADD CONSTRAINT sign_in_links_purpose_check
    CHECK (purpose IN ('sign_in','confirm','email_change_old','email_change_new'));
