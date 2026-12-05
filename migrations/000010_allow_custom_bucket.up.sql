ALTER TABLE pmrg.stored_files DROP CONSTRAINT IF EXISTS stored_files_bucket_check;
ALTER TABLE pmrg.stored_files ADD CONSTRAINT stored_files_bucket_check CHECK (length(trim(bucket)) > 0);
