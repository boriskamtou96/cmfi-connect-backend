-- Apple (5.1.1 v): an account made with Google or Apple can have no phone
-- number. NULL, not '': several accounts without a number keep the UNIQUE.
ALTER TABLE users
    ALTER COLUMN phone_number DROP NOT NULL,
    ALTER COLUMN phone_number DROP DEFAULT;

UPDATE users SET phone_number = NULL WHERE phone_number = '';
