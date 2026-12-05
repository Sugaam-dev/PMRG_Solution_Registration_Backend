ALTER TABLE pmrg.stored_files DROP CONSTRAINT IF EXISTS stored_files_bucket_check;
ALTER TABLE pmrg.stored_files ADD CONSTRAINT stored_files_bucket_check CHECK (bucket IN ('pmrg-resumes-private', 'pmrg-credentials-private', 'pmrg-appeals-private', 'pmrg-invoices-private'));
