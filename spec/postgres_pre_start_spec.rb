require 'spec_helper'
require 'open3'

RSpec.describe 'postgres job pre-start' do
  let(:release) { Bosh::Common::Template::Test::ReleaseDir.new(RELEASE_ROOT) }
  let(:job) { release.job('postgres') }

  subject(:rendered) do
    job.template('bin/pre-start').render({ 'postgres' => { 'user' => 'postgres', 'password' => 'secret' } })
  end

  it 'renders a valid bash script' do
    _, stderr, status = Open3.capture3('bash', '-n', stdin_data: rendered)
    expect(status).to be_success, stderr
  end

  it 'refuses postgres-13 data before it initialises a new database' do
    guard = rendered.index('print_director_upgrade_recommendation_for "13"')

    expect(guard).not_to be_nil
    expect(guard).to be < rendered.index('bin/initdb')
  end

  it 'does not list postgres-13 as a version whose data gets deleted' do
    expect(rendered).to include("OBSOLETE_VERSIONS=(9.4 10)\n")
  end
end
