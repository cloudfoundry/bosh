require 'open3'
require 'psych'

module Bosh::Director
  class ReleaseJob

    attr_accessor :packages

    def initialize(job_meta, release_model, release_dir, logger)
      @job_meta = job_meta
      @release_model = release_model
      @release_dir = release_dir
      @logger = logger
    end

    def update
      validate_job_meta_identifiers!

      unpack

      job_manifest = load_manifest
      normalize_release_format(job_manifest)
      # Same test the template loader uses to decide whether a job renders a monit file.
      job_manifest['has_monit_file'] = File.file?(File.join(job_dir, 'monit')) if job_manifest.key?('schema_version')

      validate_name(job_manifest)
      validate_templates(job_manifest)
      # v1 jobs keep today's monit requirement whatever their supervisor says.
      validate_monit if @schema_major < 2 || @supervisor == 'monit'
      validate_bpm_template(job_manifest)
      validate_bin_run_supervisor(job_manifest)
      validate_release_format(job_manifest)
      validate_logs(job_manifest)
      validate_properties(job_manifest)
      validate_links(job_manifest)

      job_model = Models::Template.find_or_init_from_release_meta(
        release: @release_model,
        job_meta: @job_meta,
        job_manifest: job_manifest,
      )

      if job_model.blobstore_id
        begin
          @logger.info("Deleting blob for job '#{name}/#{version}' with blobstore_id '#{job_model.blobstore_id}'")
          BlobUtil.delete_blob(job_model.blobstore_id)
          job_model.blobstore_id = nil
        rescue Bosh::Director::Blobstore::BlobstoreError => e
          @logger.info("Error deleting blob for job '#{name}/#{version}' with blobstore_id '#{job_model.blobstore_id}': #{e.inspect}")
        end
      end

      job_model.blobstore_id = BlobUtil.create_blob(job_tgz)

      job_model.save
    end

    private

    def unpack
      FileUtils.mkdir_p(job_dir)

      desc = "job '#{name}/#{version}'"
      out, err, status = Open3.capture3('tar', '-C', job_dir, '-xf', job_tgz)
      combined = [out, err].map(&:to_s).join
      if status.exitstatus != 0
        @logger.error("Extracting #{desc} archive failed in dir #{job_dir}, " +
          "tar returned #{status.exitstatus}, " +
          "output: #{combined}")
        raise JobInvalidArchive, "Extracting #{desc} archive failed. Check task debug log for details."
      end
    end

    def validate_job_meta_identifiers!
      if !@job_meta['name'].is_a?(String) || !Models::VALID_ID.match?(@job_meta['name'])
        raise JobInvalidName, "Invalid job name in release manifest: #{@job_meta['name'].inspect}"
      end
      if !@job_meta['version'].is_a?(String) || !Models::VALID_ID.match?(@job_meta['version'])
        raise ValidationInvalidValue, "Invalid job version in release manifest: #{@job_meta['version'].inspect}"
      end
    end

    def job_tgz
      @job_tgz ||= File.join(@release_dir, 'jobs', "#{name}.tgz")
    end

    def job_dir
      @job_dir ||= File.join(@release_dir, 'jobs', name)
    end

    def load_manifest
      manifest_file = File.join(job_dir, 'job.MF')
      unless File.file?(manifest_file)
        raise JobMissingManifest,
          "Missing job manifest for '#{name}'"
      end

      YAML.load_file(manifest_file, aliases: true)
    end

    def normalize_release_format(job_manifest)
      manifest_file = File.join(job_dir, 'job.MF')
      root = Psych.parse_file(manifest_file)&.root
      schema_pair = root.children.each_slice(2).find { |key, _| key.value == 'schema_version' } if root.is_a?(Psych::Nodes::Mapping)
      schema_node = schema_pair&.last
      merged_schema_declared = schema_node.nil? && job_manifest.key?('schema_version')
      merged_schema_version = job_manifest['schema_version'] if merged_schema_declared
      schema_version = if schema_node.nil?
                         if merged_schema_version.nil?
                           '1.0'
                         elsif merged_schema_version.is_a?(String) && merged_schema_version.match?(/\A(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\z/)
                           merged_schema_version
                         elsif merged_schema_version.is_a?(Integer) && merged_schema_version.positive?
                           "#{merged_schema_version}.0"
                         end
                       elsif !schema_node.is_a?(Psych::Nodes::Scalar) || schema_node.tag || schema_node.value.empty?
                         invalid_schema_version!
                       elsif schema_node.quoted
                         schema_node.value if schema_node.value.match?(/\A(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\z/)
                       elsif schema_node.value.match?(/\A[1-9][0-9]*\z/)
                         "#{schema_node.value}.0"
                       end
      invalid_schema_version! unless schema_version

      major, minor = schema_version.split('.').map(&:to_i)
      if ([major, minor] <=> [2, 0]) > 0
        raise ValidationInvalidValue, "Job '#{name}' schema_version '#{schema_version}' is newer than supported version '2.0'"
      end

      supervisor = job_manifest.key?('supervisor') ? job_manifest['supervisor'] : (major >= 2 ? 'bpm' : 'monit')
      unless %w[monit bpm none].include?(supervisor)
        raise ValidationInvalidValue, "Job '#{name}' has invalid supervisor '#{supervisor}' (expected monit, bpm, or none)"
      end
      @schema_major = major
      @supervisor = supervisor

      # Leave specs without schema_version untouched so stored v1 specs are unchanged.
      return if schema_node.nil? && !merged_schema_declared

      job_manifest['schema_version'] = schema_version
      job_manifest['supervisor'] = supervisor
    end

    def invalid_schema_version!
      raise ValidationInvalidValue,
        "Job '#{name}' schema_version must be a quoted MAJOR.MINOR string, e.g. \"2.0\" (add quotes) or a bare integer"
    end

    def validate_release_format(job_manifest)
      return unless job_manifest.key?('starts_after')

      starts_after = job_manifest['starts_after']
      unless starts_after.is_a?(Array) && starts_after.all? { |job_name| job_name.is_a?(String) && !job_name.empty? }
        raise ValidationInvalidValue, "Job '#{name}' starts_after must be a list of job names"
      end
    end

    def validate_bpm_template(job_manifest)
      return unless @supervisor == 'bpm'
      return if template_destinations(job_manifest).include?('config/bpm.yml')

      raise ValidationInvalidValue, "Job '#{name}' with supervisor 'bpm' must map a template to config/bpm.yml"
    end

    def validate_bin_run_supervisor(job_manifest)
      return unless @supervisor == 'bpm'
      return unless (template_destinations(job_manifest) & %w[bin/run bin/run.ps1]).any?

      raise ValidationInvalidValue, "Job '#{name}' cannot use supervisor 'bpm' with a bin/run template"
    end

    # Destinations as rendered: './config/bpm.yml' is written to config/bpm.yml.
    def template_destinations(job_manifest)
      templates = job_manifest.fetch('templates', {})
      return [] unless templates.is_a?(Hash)

      templates.values.map { |destination| Pathname.new(destination.to_s).cleanpath.to_s }
    end

    def validate_name(job_manifest)
      unless name == job_manifest['name']
        raise JobInvalidName, "Inconsistent name for job '#{name}' (expected: '#{name}', got: '#{job_manifest['name']}')"
      end
    end

    def validate_templates(job_manifest)
      if job_manifest['templates']
        job_manifest['templates'].each_key do |relative_path|
          path = File.join(job_dir, 'templates', relative_path)
          unless File.file?(path)
            raise JobMissingTemplateFile,
              "Missing template file '#{relative_path}' for job '#{name}'"
          end
        end
      end
    end

    def validate_monit
      main_monit_file = File.join(job_dir, 'monit')
      aux_monit_files = Dir.glob(File.join(job_dir, '*.monit'))

      unless File.exist?(main_monit_file) || aux_monit_files.size > 0
        raise JobMissingMonit, "Job '#{name}' is missing monit file"
      end
    end

    def validate_logs(job_manifest)
      if job_manifest['logs']
        unless job_manifest['logs'].is_a?(Hash)
          raise JobInvalidLogSpec,
            "Job '#{name}' has invalid logs spec format"
        end
      end
    end

    def validate_properties(job_manifest)
      if job_manifest['properties']
        unless job_manifest['properties'].is_a?(Hash)
          raise JobInvalidPropertySpec,
            "Job '#{name}' has invalid properties spec format"
        end
      end
    end

    def validate_links(job_manifest)
      validate_provide_links(job_manifest['provides'])
      validate_consume_links(job_manifest['consumes'])
    end

    def validate_provide_links(provider_links)
      return if provider_links.nil?
      raise JobInvalidLinkSpec, "Job '#{name}' has invalid spec format: 'provides' must be an array of hashes with name and type" unless provider_links.is_a?(Array)

      parsed_links = {}
      provider_links.each do |spec|
        raise JobInvalidLinkSpec, "Provides section in the release spec must be a list of hashes" unless spec.is_a?(Hash)

        if !spec.has_key?('type') || !spec.has_key?('name')
          raise JobInvalidLinkSpec, "Each provides item in the provides section of the release spec must contain 'name' and 'type'"
        end

        provider_name = spec['name']

        if spec.has_key?('optional')
          raise JobInvalidLinkSpec, "Link '#{provider_name}' of type '#{spec['type']}' is a provides link, not allowed to have 'optional' key"
        end

        if parsed_links[provider_name]
          raise JobDuplicateLinkName, "Job '#{name}' specifies duplicate provides link with name '#{provider_name}'"
        end
        parsed_links[provider_name] = true
      end
    end

    def validate_consume_links(consume_links)
      return if consume_links.nil?
      raise JobInvalidLinkSpec, "Job '#{name}' has invalid spec format: 'consumes' must be an array of hashes with name and type" unless consume_links.is_a?(Array)

      parsed_links = {}
      consume_links.each do |spec|
        raise JobInvalidLinkSpec, "Consumes section in the release spec must be a list of hashes" unless spec.is_a?(Hash)

        if !spec.has_key?('type') || !spec.has_key?('name')
          raise JobInvalidLinkSpec, "Each consumes item in the consumes section of the release spec must contain 'name' and 'type'"
        end

        consumer_name = spec['name']

        if parsed_links[consumer_name]
          raise JobDuplicateLinkName, "Job '#{name}' specifies duplicate consumes link with name '#{consumer_name}'"
        end
        parsed_links[consumer_name] = true
      end
    end

    def name
      @job_meta['name']
    end

    def version
      @job_meta['version']
    end
  end
end
