namespace :spec do
  desc 'Run all integration tests against a local sandbox'
  task :integration do
    $LOAD_PATH << File.join(BOSH_SRC_ROOT, 'spec')
    require 'integration_support/sandbox'
    IntegrationSupport::Sandbox.setup

    rspec_opts = []
    rspec_opts += ENV.fetch('RSPEC_TAGS', '').split(',').map { |t| "--tag #{t}" }

    paths = ENV.fetch('SPEC_PATH', 'spec').split(',').join(' ')

    spec_runner_command =
      if paths =~ /:\d+/ # line number was specified; run with `rspec`
        "bundle exec rspec #{rspec_opts.join(' ')}"
      else # no line number specified; run with `parallel_rspec`
        runtime_log = ENV.fetch('PARALLEL_RUNTIME_LOG', 'tmp/parallel_runtime_rspec.log')
        rspec_opts << "--format ParallelTests::RSpec::VerboseLogger"
        rspec_opts << "--format ParallelTests::RSpec::RuntimeLogger"
        rspec_opts << "--out #{runtime_log}"
        "SPEC_OPTS='#{rspec_opts.join(' ')}' bundle exec parallel_rspec --runtime-log #{runtime_log}"
      end

    proxy_env = 'https_proxy= http_proxy='

    sh("#{proxy_env} #{spec_runner_command} #{paths}")
  ensure
    IntegrationSupport::Sandbox.teardown
  end

  namespace :unit do
    def excluded_component_dirs
      ['bosh-nats-sync']
    end

    def component_dir_names
      @component_dir_names ||= (Dir['*/spec'].map { |d| File.dirname(d) } - excluded_component_dirs)
    end

    def component_symbol(component_dir_name)
      component_dir_name.gsub('-', '_').sub(/^bosh_/, '').to_sym
    end

    desc 'Run unit specs for the release (ERB templates)'
    task :release do
      sh("cd #{BOSH_REPO_ROOT} && rspec")
    end

    namespace :release do
      desc 'Run parallel unit specs for the release (ERB templates)'
      task :parallel do
        sh("cd #{BOSH_REPO_ROOT} && parallel_rspec spec")
      end
    end

    desc 'Run integration_support unit specs'
    task :integration_support do
      puts 'Run integration_support unit specs'
      sh("cd #{BOSH_REPO_ROOT}/src/ && rspec spec/integration_support/spec/")
    end

    namespace :integration_support do
      task :parallel do
        puts 'Run parallel integration_support unit specs'
        sh("cd #{BOSH_REPO_ROOT}/src/ && parallel_rspec spec/integration_support/spec/")
      end
    end

    component_dir_names.each do |component_dir_name|
      desc "Run unit tests for the #{component_dir_name} component"
      task component_symbol(component_dir_name) do
        trap('INT') { exit }
        sh("cd #{File.expand_path(component_dir_name)} && rspec")
      end

      namespace component_symbol(component_dir_name) do
        desc "Run parallel unit tests for the #{component_dir_name} component"
        task :parallel do
          trap('INT') { exit }
          sh("cd #{File.expand_path(component_dir_name)} && parallel_rspec spec")
        end
      end
    end

    desc 'Run unit tests for bosh-nats-sync (Go)'
    task :nats_sync do
      trap('INT') { exit }
      sh("cd #{File.join(BOSH_SRC_ROOT, 'bosh-nats-sync')} && go test ./...")
    end

    desc 'Run unit tests for bosh-monitor (Go)'
    task :monitor do
      trap('INT') { exit }
      sh("cd #{File.join(BOSH_SRC_ROOT, 'bosh-monitor')} && go test -race ./...")
    end

    desc 'Run all migrations tests'
    task :migrations do
      trap('INT') { exit }
      sh("cd #{File.expand_path('bosh-director')} && rspec spec/unit/db/migrations/")
    end

    desc 'Run all unit tests in parallel'
    multitask parallel: %w[spec:unit:release:parallel spec:unit:integration_support:parallel spec:unit:nats_sync spec:unit:monitor] + component_dir_names.map{|d| "spec:unit:#{component_symbol(d)}:parallel" } do
      trap('INT') { exit }
    end
  end

  desc 'Run all unit tests'
  task unit: %w[spec:unit:release spec:unit:integration_support spec:unit:nats_sync spec:unit:monitor] + component_dir_names.map{|d| "spec:unit:#{component_symbol(d)}" }
end

desc 'Run unit and integration specs'
task spec: %w[spec:unit spec:integration]
